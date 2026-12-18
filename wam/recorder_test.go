package wam

import (
	"context"
	"encoding/binary"
	"math"
	"sync"
	"testing"
	"time"
)

// decoded is a minimal reader of the WAM format, used only to check what the Recorder wrote.
type decoded struct {
	Seq     uint16
	Channel byte
	Items   []item
}

type item struct {
	Kind  string // "global", "event", "field"
	ID    uint16
	Value any
}

func decode(t *testing.T, b []byte) decoded {
	t.Helper()
	if len(b) < 8 || string(b[:3]) != "WAM" || b[3] != ProtocolVersion || b[4] != 1 {
		t.Fatalf("cabeçalho inválido: %x", b[:min(len(b), 8)])
	}
	d := decoded{Seq: binary.LittleEndian.Uint16(b[5:7]), Channel: b[7]}
	p := 8
	for p < len(b) {
		flags := b[p]
		p++
		var id uint16
		if flags&8 != 0 {
			id = binary.LittleEndian.Uint16(b[p:])
			p += 2
		} else {
			id = uint16(b[p])
			p++
		}
		kind := map[byte]string{0: "global", 1: "event", 2: "field"}[flags&3]
		var v any
		switch flags >> 4 & 15 {
		case 0:
			v = nil
		case 1:
			v = int64(0)
		case 2:
			v = int64(1)
		case 3:
			v = int64(int8(b[p]))
			p++
		case 4:
			v = int64(int16(binary.LittleEndian.Uint16(b[p:])))
			p += 2
		case 5:
			v = int64(int32(binary.LittleEndian.Uint32(b[p:])))
			p += 4
		case 7:
			v = math.Float64frombits(binary.LittleEndian.Uint64(b[p:]))
			p += 8
		case 8:
			n := int(b[p])
			v = string(b[p+1 : p+1+n])
			p += 1 + n
		default:
			t.Fatalf("tipo %d não tratado", flags>>4&15)
		}
		d.Items = append(d.Items, item{kind, id, v})
	}
	return d
}

type upload struct {
	buf  []byte
	time int64
}

type harness struct {
	mu      sync.Mutex
	now     time.Time
	uploads []upload
	fail    func(n int) error
	calls   int
}

func (h *harness) Now() time.Time { h.mu.Lock(); defer h.mu.Unlock(); return h.now }
func (h *harness) advance(d time.Duration) {
	h.mu.Lock()
	h.now = h.now.Add(d)
	h.mu.Unlock()
}
func (h *harness) upload(_ context.Context, b []byte, ts int64) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls++
	if h.fail != nil {
		if err := h.fail(h.calls); err != nil {
			return err
		}
	}
	h.uploads = append(h.uploads, upload{append([]byte(nil), b...), ts})
	return nil
}

func newRecorder(t *testing.T, h *harness, rnd float64) *Recorder {
	t.Helper()
	r, err := New(Config{
		Globals:   map[uint16]any{GlobalPlatform: PlatformWebClient, GlobalAppVersion: "2.3000.1", GlobalAppIsBetaRelease: false},
		Sequence:  &MemorySequence{},
		Upload:    h.upload,
		Now:       h.Now,
		Rand:      func() float64 { return rnd },
		Buffering: time.Hour, // o teste chama Flush/process à mão
		Rotate:    120 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func ev(id uint16, w int) Event { return Event{ID: id, Weight: w, Fields: []Field{{1, true}, {3, 0}}} }

func TestSamplingKeepsOneInWeight(t *testing.T) {
	h := &harness{now: time.Unix(1_800_000_000, 0)}
	// com Rand = 0.04 e peso 20: 0.04*20 = 0.8 <= 1, entra; com 0.06: 1.2 > 1, sai
	kept := newRecorder(t, h, 0.04)
	kept.Commit(ev(476, 20))
	if len(kept.pending) != 1 {
		t.Fatalf("evento amostrado deveria entrar, pendentes=%d", len(kept.pending))
	}
	dropped := newRecorder(t, h, 0.06)
	dropped.Commit(ev(476, 20))
	if len(dropped.pending) != 0 {
		t.Fatalf("evento fora da amostra não deveria entrar, pendentes=%d", len(dropped.pending))
	}
	all := newRecorder(t, h, 0.999)
	all.Commit(ev(476, 1))
	if len(all.pending) != 1 {
		t.Fatal("peso 1 entra sempre")
	}
}

func TestFirstBufferGoesOutAtOnceThenRotates(t *testing.T) {
	h := &harness{now: time.Unix(1_800_000_000, 0)}
	r := newRecorder(t, h, 0)
	r.Commit(ev(476, 1))
	r.process(context.Background(), false)
	if len(h.uploads) != 1 {
		t.Fatalf("o primeiro buffer sai logo: %d envios", len(h.uploads))
	}
	d := decode(t, h.uploads[0].buf)
	if d.Seq != 1 || d.Channel != 0 {
		t.Fatalf("seq/canal: %d/%d", d.Seq, d.Channel)
	}

	h.advance(30 * time.Second)
	r.Commit(ev(476, 1))
	r.process(context.Background(), false)
	if len(h.uploads) != 1 {
		t.Fatal("antes de 120 s o buffer fica em memória")
	}
	h.advance(100 * time.Second)
	r.Commit(ev(478, 1))
	r.process(context.Background(), false)
	if len(h.uploads) != 2 {
		t.Fatalf("passados 120 s o buffer sai: %d envios", len(h.uploads))
	}
	if d := decode(t, h.uploads[1].buf); d.Seq != 2 {
		t.Fatalf("segundo buffer deveria ter seq 2, tem %d", d.Seq)
	}
}

func TestGlobalsOnlyWhenChangedAndAscending(t *testing.T) {
	h := &harness{now: time.Unix(1_800_000_000, 0)}
	r := newRecorder(t, h, 0)
	r.Commit(ev(476, 1))
	r.Commit(ev(478, 1))
	h.advance(time.Second)
	r.process(context.Background(), true)
	d := decode(t, h.uploads[0].buf)
	var globals []uint16
	var times int
	for _, it := range d.Items {
		if it.Kind == "global" {
			globals = append(globals, it.ID)
			if it.ID == GlobalEventTime {
				times++
			}
		}
	}
	// 11, 17, 21 do início, depois 47 antes de cada evento; o segundo evento só repete o 47 se o valor mudar.
	want := []uint16{11, 17, 21, 47, 47}
	if len(globals) != len(want) {
		t.Fatalf("globais escritos %v, esperado %v", globals, want)
	}
	for i := range want {
		if globals[i] != want[i] {
			t.Fatalf("globais escritos %v, esperado %v", globals, want)
		}
	}
	if d.Items[len(d.Items)-1].Kind != "field" {
		t.Fatal("o buffer termina no último campo do último evento")
	}
}

func TestEventValueIsNegativeWeight(t *testing.T) {
	h := &harness{now: time.Unix(1_800_000_000, 0)}
	r := newRecorder(t, h, 0)
	r.Commit(ev(476, 20))
	r.process(context.Background(), true)
	for _, it := range decode(t, h.uploads[0].buf).Items {
		if it.Kind == "event" && it.Value != int64(-20) {
			t.Fatalf("valor do evento %v, esperado -20", it.Value)
		}
	}
}

func TestServerErrorRetriesThenKeeps(t *testing.T) {
	h := &harness{now: time.Unix(1_800_000_000, 0)}
	h.fail = func(n int) error {
		if n <= 2 {
			return &UploadError{Code: 503, Text: "service-unavailable"}
		}
		return nil
	}
	r := newRecorder(t, h, 0)
	r.Commit(ev(476, 1))
	start := time.Now()
	r.process(context.Background(), true)
	if time.Since(start) < 900*time.Millisecond {
		t.Fatal("deveria esperar o backoff entre as duas tentativas")
	}
	if len(h.uploads) != 0 || len(r.unsent) != 1 {
		t.Fatalf("depois de 2 falhas o buffer fica guardado: envios=%d guardados=%d", len(h.uploads), len(r.unsent))
	}
	r.Commit(ev(478, 1))
	r.process(context.Background(), true)
	if len(h.uploads) != 2 || len(r.unsent) != 0 {
		t.Fatalf("na rodada seguinte os dois saem: envios=%d guardados=%d", len(h.uploads), len(r.unsent))
	}
}

func TestClientErrorDropsBuffer(t *testing.T) {
	h := &harness{now: time.Unix(1_800_000_000, 0)}
	h.fail = func(int) error { return &UploadError{Code: 400, Text: "bad-request"} }
	r := newRecorder(t, h, 0)
	r.Commit(ev(476, 1))
	r.process(context.Background(), true)
	if h.calls != 1 || len(r.unsent) != 0 {
		t.Fatalf("4xx não repete nem guarda: chamadas=%d guardados=%d", h.calls, len(r.unsent))
	}
}

func TestBuilders(t *testing.T) {
	s := E2eMessageSend(SendParams{CiphertextType: CiphertextPreKey, Destination: DestinationIndividual, ReceiverDevice: DeviceOtherPrimary, IsLid: true, MediaType: MediaTypeNone, Success: true})
	if s.Weight != WeightE2eMessageSend || s.ID != 476 {
		t.Fatalf("envio: %+v", s)
	}
	f := E2eMessageSend(SendParams{Success: false, FailureReason: new(int)})
	if f.Weight != 1 {
		t.Fatal("falha de envio sempre vai")
	}
	r := E2eMessageRecv(RecvParams{Success: true})
	if r.Weight != 1000 || r.ID != 478 {
		t.Fatalf("recebimento: %+v", r)
	}
	if v, ok := MediaType("image"); !ok || v != 2 {
		t.Fatal("image -> PHOTO")
	}
	if _, ok := MediaType("nao_mapeado"); ok {
		t.Fatal("tipo não mapeado não pode virar evento com tipo errado")
	}
}

type slowSeq struct{ release chan struct{} }

func (s slowSeq) Next() (uint16, error) { <-s.release; return 7, nil }

func TestSlowSequenceDoesNotBlockCommit(t *testing.T) {
	h := &harness{now: time.Unix(1_800_000_000, 0)}
	rel := make(chan struct{})
	r, _ := New(Config{Sequence: slowSeq{rel}, Upload: h.upload, Now: h.Now, Rand: func() float64 { return 0 }, Buffering: time.Hour})
	r.Commit(ev(476, 1))
	done := make(chan struct{})
	go func() { r.process(context.Background(), true); close(done) }()
	time.Sleep(50 * time.Millisecond) // process está esperando a sequência
	committed := make(chan struct{})
	go func() { r.Commit(ev(478, 1)); close(committed) }()
	select {
	case <-committed:
	case <-time.After(time.Second):
		t.Fatal("Commit ficou preso esperando a sequência do banco")
	}
	close(rel)
	<-done
	if d := decode(t, h.uploads[0].buf); d.Seq != 7 {
		t.Fatalf("sequência escolhida na hora do envio: %d", d.Seq)
	}
}
