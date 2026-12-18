package wam

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"sort"
	"sync"
	"time"
)

// Limits and cadence of the web client (WAWebWamConstants).
const (
	MaxBufferSize    = 50000
	MaxUploadSize    = 64000
	BufferingTime    = 5 * time.Second
	RotateInterval   = 120 * time.Second
	maxUploadTries   = 2
	maxBackoff       = 120 * time.Second
	baseBackoff      = time.Second
	maxUnsentBuffers = 8
)

// UploadError is returned by an Uploader when the server answered with an error. Codes >= 500 are retried.
type UploadError struct {
	Code int
	Text string
}

func (e *UploadError) Error() string { return fmt.Sprintf("wam upload: %d %s", e.Code, e.Text) }

// Uploader sends one finished buffer in a w:stats IQ; unixTime is the t attribute.
type Uploader func(ctx context.Context, buffer []byte, unixTime int64) error

// SequenceStore hands out the sequence number of each new buffer. The web client keeps it per device, so an
// application should persist it; MemorySequence is only good for tests and short-lived processes.
type SequenceStore interface {
	Next() (uint16, error)
}

// MemorySequence counts from 1 and wraps around, in memory only.
type MemorySequence struct {
	mu sync.Mutex
	n  uint16
}

// Next implements SequenceStore.
func (m *MemorySequence) Next() (uint16, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.n++
	if m.n == 0 {
		m.n = 1
	}
	return m.n, nil
}

// Config builds a Recorder.
type Config struct {
	// Globals are the attributes written at the start of every buffer (regular channel).
	Globals  map[uint16]any
	Sequence SequenceStore
	Upload   Uploader
	// Optional overrides (tests).
	Now       func() time.Time
	Rand      func() float64
	Buffering time.Duration
	Rotate    time.Duration
	Logf      func(format string, args ...any)
}

type queued struct {
	ev   Event
	time int64
}

// Recorder collects events, writes them as WAM buffers and uploads them the way the web client does:
// events wait up to 5 s in memory, a buffer rotates every 120 s when it has events (the first one goes out at
// once) or when it passes 50 000 bytes, and sampled-out events are never written.
type Recorder struct {
	cfg Config

	mu        sync.Mutex
	pending   []queued
	timer     *time.Timer
	enc       *Encoder
	prev      map[uint16]any
	dirty     map[uint16]any
	events    int
	globals   map[uint16]any
	lastRot   time.Time
	rotated   bool
	unsent    [][]byte
	closed    bool
	uploading sync.Mutex
}

// New returns a Recorder. Upload and Sequence are required.
func New(cfg Config) (*Recorder, error) {
	if cfg.Upload == nil || cfg.Sequence == nil {
		return nil, errors.New("wam: Upload and Sequence are required")
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Rand == nil {
		cfg.Rand = rand.Float64
	}
	if cfg.Buffering == 0 {
		cfg.Buffering = BufferingTime
	}
	if cfg.Rotate == 0 {
		cfg.Rotate = RotateInterval
	}
	if cfg.Logf == nil {
		cfg.Logf = func(string, ...any) {}
	}
	r := &Recorder{cfg: cfg, globals: map[uint16]any{}}
	for k, v := range cfg.Globals {
		r.globals[k] = v
	}
	return r, nil
}

// SetGlobal changes a global attribute; it is written in the next event after the change.
func (r *Recorder) SetGlobal(id uint16, value any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.globals[id] = value
	if r.dirty != nil {
		r.dirty[id] = value
	}
}

// Commit queues an event. Events dropped by sampling cost nothing.
func (r *Recorder) Commit(ev Event) {
	if ev.Weight != 0 && r.cfg.Rand()*float64(ev.Weight) > 1 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return
	}
	r.pending = append(r.pending, queued{ev: ev, time: r.cfg.Now().Unix()})
	if r.timer == nil {
		r.timer = time.AfterFunc(r.cfg.Buffering, func() { r.process(context.Background(), false) })
	}
}

// Flush writes what is pending and uploads the current buffer now.
func (r *Recorder) Flush(ctx context.Context) { r.process(ctx, true) }

// Close flushes and stops the recorder.
func (r *Recorder) Close(ctx context.Context) {
	r.process(ctx, true)
	r.mu.Lock()
	r.closed = true
	if r.timer != nil {
		r.timer.Stop()
	}
	r.mu.Unlock()
}

// newBuffer starts a buffer; its sequence number is set at upload time, so no storage call happens under r.mu.
func (r *Recorder) newBuffer() {
	r.enc = NewEncoder(Regular, 0)
	r.prev = map[uint16]any{}
	r.dirty = make(map[uint16]any, len(r.globals)+1)
	for k, v := range r.globals {
		r.dirty[k] = v
	}
	r.events = 0
}

func (r *Recorder) writeDirty() {
	ids := make([]int, 0, len(r.dirty))
	for id := range r.dirty {
		ids = append(ids, int(id))
	}
	sort.Ints(ids)
	for _, i := range ids {
		id := uint16(i)
		v := r.dirty[id]
		if b, ok := v.(bool); ok {
			if b {
				v = 1
			} else {
				v = 0
			}
		}
		if f, ok := v.(float64); ok && f != f {
			continue
		}
		if prev, seen := r.prev[id]; id != GlobalEventTime && seen && prev == v {
			continue
		}
		r.prev[id] = v
		r.enc.Global(id, v)
	}
	r.dirty = map[uint16]any{}
}

// process turns pending events into buffer bytes and uploads when the cadence asks for it.
func (r *Recorder) process(ctx context.Context, force bool) {
	r.mu.Lock()
	r.timer = nil
	batch := r.pending
	r.pending = nil
	var out []*Encoder
	for _, q := range batch {
		if r.enc == nil || r.enc.Len() > MaxBufferSize {
			if r.enc != nil && r.events > 0 {
				out = append(out, r.enc)
			}
			r.newBuffer()
		}
		r.dirty[GlobalEventTime] = q.time
		r.writeDirty()
		r.enc.Event(q.ev.ID, q.ev.Weight, q.ev.Fields)
		r.events++
	}
	now := r.cfg.Now()
	if r.enc != nil && r.events > 0 && (force || r.enc.Len() > MaxBufferSize || !r.rotated || !now.Before(r.lastRot.Add(r.cfg.Rotate))) {
		out = append(out, r.enc)
		r.enc = nil
	}
	kept := r.unsent
	r.unsent = nil
	r.mu.Unlock()
	send := kept
	for _, enc := range out {
		seq, err := r.cfg.Sequence.Next()
		if err != nil {
			r.cfg.Logf("wam: sequence: %v (buffer dropped)", err)
			continue
		}
		enc.SetSequence(seq)
		send = append(send, enc.Bytes())
	}
	if len(send) > 0 {
		r.uploadAll(ctx, send)
	}
}

func (r *Recorder) uploadAll(ctx context.Context, bufs [][]byte) {
	r.uploading.Lock()
	defer r.uploading.Unlock()
	var failed [][]byte
	for _, b := range bufs {
		if len(b) > MaxUploadSize {
			r.cfg.Logf("wam: dropping %d byte buffer (limit %d)", len(b), MaxUploadSize)
			continue
		}
		if !r.uploadOne(ctx, b) {
			failed = append(failed, b)
		}
	}
	r.mu.Lock()
	r.rotated = true
	r.lastRot = r.cfg.Now()
	if len(failed) > 0 {
		r.unsent = append(failed, r.unsent...)
		if len(r.unsent) > maxUnsentBuffers {
			r.unsent = r.unsent[len(r.unsent)-maxUnsentBuffers:]
		}
	}
	r.mu.Unlock()
}

// uploadOne mirrors WAWebUploadStatsBackend: a 5xx is retried with backoff, any other answer is final.
// It reports false when the buffer should be kept for the next round.
func (r *Recorder) uploadOne(ctx context.Context, b []byte) bool {
	for try := 1; ; try++ {
		err := r.cfg.Upload(ctx, b, r.cfg.Now().Unix())
		if err == nil {
			return true
		}
		var ue *UploadError
		if errors.As(err, &ue) && ue.Code < 500 {
			r.cfg.Logf("wam: server refused buffer: %v", err)
			return true
		}
		if try >= maxUploadTries || ctx.Err() != nil {
			r.cfg.Logf("wam: upload failed, keeping buffer: %v", err)
			return false
		}
		select {
		case <-time.After(backoff(try)):
		case <-ctx.Done():
			return false
		}
	}
}

func backoff(try int) time.Duration {
	d := baseBackoff << (try - 1)
	if d > maxBackoff {
		d = maxBackoff
	}
	return d
}
