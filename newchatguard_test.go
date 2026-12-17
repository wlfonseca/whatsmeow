// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

package whatsmeow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"google.golang.org/protobuf/proto"

	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/socket"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	waLog "go.mau.fi/whatsmeow/util/log"
)

var (
	guardOwnPN  = types.NewADJID("15550000001", 0, 5)
	guardOwnLID = types.JID{User: "100000000000001", Device: 5, Server: types.HiddenUserServer}
	guardPN     = types.NewJID("15550000002", types.DefaultUserServer)
	guardLID    = types.NewJID("100000000000002", types.HiddenUserServer)
	guardGroup  = types.NewJID("120363000000000001", types.GroupServer)
)

type guardStore struct {
	*store.NoopStore
	lock   sync.Mutex
	tokens map[types.JID]store.PrivacyToken
	err    error
	lidErr error
}

func (s *guardStore) GetPrivacyToken(_ context.Context, user types.JID) (*store.PrivacyToken, error) {
	s.lock.Lock()
	defer s.lock.Unlock()
	if token, ok := s.tokens[user]; ok {
		return &token, s.err
	}
	return nil, s.err
}

func (s *guardStore) GetLIDForPN(_ context.Context, pn types.JID) (types.JID, error) {
	if pn.User == guardPN.User {
		return guardLID, s.lidErr
	}
	return types.EmptyJID, s.lidErr
}

func (s *guardStore) GetPNForLID(_ context.Context, lid types.JID) (types.JID, error) {
	if lid.User == guardLID.User {
		return guardPN, nil
	}
	return types.EmptyJID, nil
}

type guardEnv struct {
	t        *testing.T
	cli      *Client
	store    *guardStore
	timelock string
	cap      string
	queryErr error
	queries  atomic.Int32
	frames   atomic.Int32
	updates  chan types.NewChatRestriction
}

const (
	noTimelock = `{"xwa2_fetch_account_reachout_timelock":{"is_active":false,"time_enforcement_ends":null,"enforcement_type":null}}`
	noCap      = `{"xwa2_message_capping_info":{"capping_status":"NONE","total_quota":200,"used_quota":3,"cycle_start_timestamp":"1","cycle_end_timestamp":"2","server_sent_timestamp":"1"}}`
)

// newGuardEnv returns a client connected to a websocket that only counts the frames it gets.
func newGuardEnv(t *testing.T, opts *NewChatGuardOptions) *guardEnv {
	env := &guardEnv{t: t, timelock: noTimelock, cap: noCap, updates: make(chan types.NewChatRestriction, 16)}
	env.store = &guardStore{NoopStore: &store.NoopStore{}, tokens: map[types.JID]store.PrivacyToken{}}
	device := *store.NoopDevice
	device.ID, device.LID = &guardOwnPN, guardOwnLID
	device.SetAllStores(env.store)
	device.LIDs = env.store
	env.cli = NewClient(&device, waLog.Noop)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		for {
			if _, _, err = conn.Read(context.Background()); err != nil {
				return
			}
			env.frames.Add(1)
		}
	}))
	frameSocket := socket.NewFrameSocket(waLog.Noop, http.DefaultClient)
	frameSocket.URL = "ws" + strings.TrimPrefix(server.URL, "http")
	if err := frameSocket.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	handshake := socket.NewNoiseHandshake()
	handshake.Start(socket.NoiseStartPattern, frameSocket.Header)
	noise, err := handshake.Finish(frameSocket, func(context.Context, []byte) {}, func(context.Context, *socket.NoiseSocket, bool) {})
	if err != nil {
		t.Fatal(err)
	}
	env.cli.socket = noise
	t.Cleanup(func() {
		frameSocket.Close(0)
		server.Close()
	})
	// The only known device is this one, so sending doesn't need any signal sessions.
	for _, jid := range []types.JID{guardLID, guardOwnLID.ToNonAD(), guardOwnPN.ToNonAD()} {
		env.cli.userDevicesCache[jid] = deviceCache{devices: []types.JID{guardOwnLID}}
	}
	// Pretend that tokens were just issued, so each message sends exactly one frame.
	env.cli.tcTokenSenderTS[guardLID] = time.Now()
	env.cli.tcTokenSenderTS[guardOwnLID.ToNonAD()] = time.Now()
	if opts != nil {
		env.cli.EnableNewChatGuard(*opts)
		env.cli.newChatGuard.query = env.query
	}
	env.cli.AddEventHandler(func(evt any) {
		if update, ok := evt.(*events.NewChatRestrictionUpdate); ok {
			env.updates <- update.NewChatRestriction
		}
	})
	return env
}

func (env *guardEnv) query(_ context.Context, queryID string, variables any) (json.RawMessage, error) {
	env.queries.Add(1)
	if env.queryErr != nil {
		return nil, env.queryErr
	}
	encoded, _ := json.Marshal(variables)
	switch {
	case queryID == queryFetchReachoutTimelock && string(encoded) == `{}`:
		return json.RawMessage(env.timelock), nil
	case queryID == queryFetchNewChatCap && string(encoded) == `{"input":{"type":"INDIVIDUAL_NEW_CHAT_THREAD"}}`:
		return json.RawMessage(env.cap), nil
	}
	return nil, fmt.Errorf("unexpected query %s %s", queryID, encoded)
}

func (env *guardEnv) notify(payload string) {
	env.cli.handleMexNotification(context.Background(), &waBinary.Node{
		Tag:     "notification",
		Content: []waBinary.Node{{Tag: "update", Content: []byte(payload)}},
	})
}

func (env *guardEnv) notifyTimelock(active bool, ends string) {
	env.notify(fmt.Sprintf(`{"data":{"xwa2_notify_account_reachout_timelock":{"is_active":%t,"time_enforcement_ends":%s,"enforcement_type":"DEFAULT"}}}`, active, ends))
}

func (env *guardEnv) notifyCap(status string, end time.Time, sent int64) {
	env.notify(fmt.Sprintf(`{"data":{"xwa2_notify_new_chat_messages_capping_info_update":{"capping_status":"%s","total_quota":200,"used_quota":"200","cycle_start_timestamp":"1","cycle_end_timestamp":"%d","server_sent_timestamp":%d}}}`, status, end.Unix(), sent))
}

func unixJSON(ts time.Time) string { return fmt.Sprintf(`"%d"`, ts.Unix()) }

var guardText = &waE2E.Message{Conversation: proto.String("hi")}

// send returns the error of SendMessage. The fake server answers with the given error code.
func (env *guardEnv) send(to types.JID, msg *waE2E.Message, code int, extra ...SendRequestExtra) error {
	env.t.Helper()
	req := SendRequestExtra{}
	if len(extra) > 0 {
		req = extra[0]
	}
	req.ID, req.Timeout = env.cli.GenerateMessageID(), 5*time.Second
	before := env.frames.Load()
	done := make(chan struct{})
	defer close(done)
	go func() {
		ack := &waBinary.Node{Tag: "ack", Attrs: waBinary.Attrs{"id": string(req.ID), "t": "1", "error": fmt.Sprint(code)}}
		if code == 0 {
			delete(ack.Attrs, "error")
		}
		for !env.cli.receiveResponse(context.Background(), ack) {
			select {
			case <-done:
				return
			case <-time.After(time.Millisecond):
			}
		}
	}()
	_, err := env.cli.SendMessage(context.Background(), to, msg, req)
	if !errors.Is(err, ErrNewChatLocked) {
		env.waitFor("frame", func() bool { return env.frames.Load() > before })
	}
	return err
}

func (env *guardEnv) expectLocked(to types.JID, reason types.NewChatLockReason, until time.Time) {
	env.t.Helper()
	before := env.frames.Load()
	err := env.send(to, guardText, 0)
	var locked *NewChatLockedError
	if !errors.Is(err, ErrNewChatLocked) || !errors.As(err, &locked) {
		env.t.Fatalf("expected lock, got %v", err)
	}
	if locked.Reason != reason || locked.Until.Unix() != until.Unix() {
		env.t.Fatalf("unexpected lock %+v", locked)
	}
	if errors.Is(err, ErrServerReturnedError) || strings.Contains(err.Error(), "server returned error") {
		env.t.Fatalf("local lock looks like a server error: %v", err)
	}
	time.Sleep(20 * time.Millisecond)
	if after := env.frames.Load(); after != before {
		env.t.Fatalf("%d frames sent for a blocked message", after-before)
	}
}

func (env *guardEnv) expectSent(to types.JID, msg *waE2E.Message, extra ...SendRequestExtra) {
	env.t.Helper()
	if err := env.send(to, msg, 0, extra...); err != nil {
		env.t.Fatalf("expected message to be sent, got %v", err)
	}
}

func (env *guardEnv) waitFor(what string, cond func() bool) {
	env.t.Helper()
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(2 * time.Millisecond) {
		if cond() {
			return
		}
	}
	env.t.Fatalf("timed out waiting for %s", what)
}

func (env *guardEnv) setToken(ts time.Time) {
	env.store.lock.Lock()
	defer env.store.lock.Unlock()
	env.store.tokens[guardLID] = store.PrivacyToken{User: guardLID, Token: []byte{1}, Timestamp: ts}
}

func TestNewChatGuardTimelock(t *testing.T) {
	until := time.Now().Add(time.Hour)
	env := newGuardEnv(t, &NewChatGuardOptions{})
	env.expectSent(guardPN, guardText) // unknown state
	env.notifyTimelock(true, unixJSON(until))
	env.expectLocked(guardPN, types.NewChatLockTimelock, until)
	env.expectLocked(guardLID, types.NewChatLockTimelock, until)
	// Never seen before: not even the LID is queried from the server.
	env.expectLocked(types.NewJID("15550000009", types.DefaultUserServer), types.NewChatLockTimelock, until)

	env.setToken(time.Now())
	env.expectSent(guardPN, guardText)
	env.setToken(time.Now().Add(-40 * 24 * time.Hour))
	env.expectLocked(guardPN, types.NewChatLockTimelock, until)

	env.notifyTimelock(false, "null")
	env.expectSent(guardPN, guardText)
}

func TestNewChatGuardDeadlines(t *testing.T) {
	env := newGuardEnv(t, &NewChatGuardOptions{})
	now := time.Now()
	env.cli.newChatGuard.now = func() time.Time { return now }

	env.notifyTimelock(true, unixJSON(now.Add(-time.Second)))
	env.expectSent(guardPN, guardText)

	for _, missing := range []string{"null", `"0"`} {
		env.notifyTimelock(true, missing)
		env.expectLocked(guardPN, types.NewChatLockTimelock, now.Add(time.Minute))
		if !env.cli.NewChatRestriction().Timelock.UntilAssumed {
			t.Fatal("assumed deadline not flagged")
		}
		now = now.Add(61 * time.Second)
		env.expectSent(guardPN, guardText)
	}
}

func TestNewChatGuardCap(t *testing.T) {
	end := time.Now().Add(24 * time.Hour)
	env := newGuardEnv(t, &NewChatGuardOptions{})
	for i, status := range []string{"FIRST_WARNING", "SECOND_WARNING", "SOMETHING_NEW"} {
		env.notifyCap(status, end, int64(10+i))
		env.expectSent(guardPN, guardText)
	}
	env.notifyCap("CAPPED", end, 20)
	env.expectLocked(guardPN, types.NewChatLockCapped, end)
	env.setToken(time.Now().Add(-40 * 24 * time.Hour))
	env.expectLocked(guardPN, types.NewChatLockCapped, end)
	env.setToken(time.Now())
	env.expectSent(guardPN, guardText)
	env.setToken(time.Time{})

	env.notifyCap("NONE", end, 19)
	env.expectLocked(guardPN, types.NewChatLockCapped, end) // stale notification
	env.notifyCap("CAPPED", time.Now().Add(-time.Minute), 21)
	env.expectSent(guardPN, guardText) // cycle ended
	env.notifyCap("CAPPED", time.Unix(0, 0), 22)
	env.expectSent(guardPN, guardText) // unknown cycle
}

func TestNewChatGuardNeverBlocks(t *testing.T) {
	env := newGuardEnv(t, &NewChatGuardOptions{})
	until := time.Now().Add(time.Hour)
	env.notifyTimelock(true, unixJSON(until))
	env.notifyCap("CAPPED", until, 1)
	key := env.cli.BuildMessageKey(guardPN, guardPN, "ABC")

	for name, msg := range map[string]*waE2E.Message{
		"revoke":   env.cli.BuildRevoke(guardPN, types.EmptyJID, "ABC"),
		"edit":     env.cli.BuildEdit(guardPN, "ABC", guardText),
		"reaction": env.cli.BuildReaction(guardPN, guardPN, "ABC", "x"),
		"vote":     {PollUpdateMessage: &waE2E.PollUpdateMessage{PollCreationMessageKey: key}},
	} {
		t.Run(name, func(t *testing.T) { env.expectSent(guardPN, msg) })
	}
	env.expectSent(guardOwnLID.ToNonAD(), guardText)
	env.cli.groupCache[guardGroup] = &groupMetaCache{AddressingMode: types.AddressingModeLID, Members: []types.JID{guardOwnLID.ToNonAD()}}
	for name, jid := range map[string]types.JID{
		"group": guardGroup, "status": types.StatusBroadcastJID, "psa": types.PSAJID, "bot": types.NewMetaAIJID,
		"own pn": guardOwnPN.ToNonAD(), "newsletter": types.NewJID("1", types.NewsletterServer),
	} {
		if err := env.cli.newChatGuard.check(context.Background(), jid, guardText, false); err != nil {
			t.Errorf("%s blocked: %v", name, err)
		}
	}
	if err := env.cli.newChatGuard.check(context.Background(), guardLID, guardText, true); err != nil {
		t.Errorf("peer message blocked: %v", err)
	}
	env.expectLocked(guardPN, types.NewChatLockTimelock, until)

	env.store.err = errors.New("database is down")
	env.expectSent(guardPN, guardText)
	env.store.err, env.store.lidErr = nil, errors.New("database is down")
	if err := env.cli.newChatGuard.check(context.Background(), guardPN, guardText, false); err != nil {
		t.Errorf("blocked without knowing the LID: %v", err)
	}
}

func TestNewChatGuardRecentMessages(t *testing.T) {
	until := time.Now().Add(time.Hour)
	incoming := func(ts time.Time) *events.Message {
		return &events.Message{Info: types.MessageInfo{Timestamp: ts, MessageSource: types.MessageSource{Chat: guardLID, Sender: guardLID, SenderAlt: guardPN}}}
	}
	t.Run("seen by the client", func(t *testing.T) {
		env := newGuardEnv(t, &NewChatGuardOptions{})
		env.notifyTimelock(true, unixJSON(until))
		own := incoming(time.Now())
		own.Info.IsFromMe = true
		group := incoming(time.Now())
		group.Info.Chat, group.Info.IsGroup = guardGroup, true
		for _, evt := range []*events.Message{own, group, incoming(time.Now().Add(-40 * 24 * time.Hour))} {
			env.cli.dispatchEvent(evt)
			env.expectLocked(guardPN, types.NewChatLockTimelock, until)
		}
		env.cli.dispatchEvent(incoming(time.Now()))
		env.expectSent(guardPN, guardText)
	})
	t.Run("callback", func(t *testing.T) {
		var wrote bool
		var hookErr error
		var calls int
		env := newGuardEnv(t, &NewChatGuardOptions{HasRecentMessageFrom: func(_ context.Context, lid, pn types.JID, since time.Time) (bool, error) {
			calls++
			if lid != guardLID || pn != guardPN || time.Since(since) < 21*24*time.Hour {
				t.Errorf("unexpected callback arguments %v %v %v", lid, pn, since)
			}
			return wrote, hookErr
		}})
		env.expectSent(guardPN, guardText)
		if calls != 0 {
			t.Fatal("callback called without a lock")
		}
		env.notifyTimelock(true, unixJSON(until))
		env.expectLocked(guardPN, types.NewChatLockTimelock, until)
		hookErr = errors.New("timeout")
		env.expectSent(guardPN, guardText)
		wrote, hookErr = true, nil
		env.expectSent(guardPN, guardText)
	})
}

func TestNewChatGuardQueries(t *testing.T) {
	until := time.Now().Add(time.Hour)
	env := newGuardEnv(t, &NewChatGuardOptions{})
	now := time.Now()
	env.cli.newChatGuard.now = func() time.Time { return now }

	env.timelock = fmt.Sprintf(`{"xwa2_fetch_account_reachout_timelock":{"is_active":true,"time_enforcement_ends":%s,"enforcement_type":"BIZ_QUALITY"}}`, unixJSON(until))
	for range 3 {
		if err := env.send(guardPN, guardText, 463); !errors.Is(err, ErrServerReturnedError) || !strings.HasSuffix(err.Error(), " 463") {
			// Once the first refusal has been handled, the next one is stopped locally.
			if !errors.Is(err, ErrNewChatLocked) {
				t.Fatalf("unexpected error: %v", err)
			}
		}
	}
	env.waitFor("lock", func() bool { return env.cli.NewChatRestriction().Cap.Known })
	env.expectLocked(guardPN, types.NewChatLockTimelock, until)
	env.setToken(time.Now())
	_ = env.send(guardPN, guardText, 463)
	_ = env.send(guardPN, guardText, 500)
	env.cli.dispatchEvent(&events.Connected{})
	env.cli.dispatchEvent(&events.Connected{})
	env.waitFor("connect queries", func() bool { return env.queries.Load() == 4 })
	time.Sleep(30 * time.Millisecond)
	if count := env.queries.Load(); count != 4 {
		t.Fatalf("expected one round (2 queries) per reason, got %d queries", count)
	}
	now = now.Add(newChatQueryInterval)
	_ = env.send(guardPN, guardText, 475)
	env.waitFor("another round", func() bool { return env.queries.Load() == 6 })
}

func TestNewChatGuardCappedResponse(t *testing.T) {
	end := time.Now().Add(time.Hour)
	env := newGuardEnv(t, &NewChatGuardOptions{})
	env.notifyCap("SECOND_WARNING", end, 1)
	env.queryErr = errors.New("offline")
	if err := env.send(guardPN, guardText, 475); !errors.Is(err, ErrServerReturnedError) {
		t.Fatal(err)
	}
	env.expectLocked(guardPN, types.NewChatLockCapped, end)
}

func TestNewChatGuardFailedQuery(t *testing.T) {
	env := newGuardEnv(t, &NewChatGuardOptions{})
	env.queryErr = errors.New("offline")
	env.cli.dispatchEvent(&events.Connected{})
	env.waitFor("queries", func() bool { return env.queries.Load() == 2 })
	env.expectSent(guardPN, guardText)
	if state := env.cli.NewChatRestriction(); state != (types.NewChatRestriction{}) {
		t.Fatalf("state after failed queries: %+v", state)
	}
	// Neither broken data nor an empty response may lock.
	env.queryErr = nil
	env.timelock, env.cap = `{"xwa2_fetch_account_reachout_timelock":null}`, `{"xwa2_message_capping_info":5}`
	env.cli.newChatGuard.fetch(0, 0)
	env.expectSent(guardPN, guardText)
}

func TestNewChatGuardOldResponseLosesToNotification(t *testing.T) {
	until := time.Now().Add(time.Hour)
	env := newGuardEnv(t, &NewChatGuardOptions{})
	env.notifyTimelock(true, unixJSON(until))
	env.cli.newChatGuard.fetch(0, 0) // requested before the notification
	env.expectLocked(guardPN, types.NewChatLockTimelock, until)
}

func TestNewChatGuardUpdateEvent(t *testing.T) {
	until := time.Now().Add(time.Hour)
	env := newGuardEnv(t, &NewChatGuardOptions{})
	var notified int
	env.cli.AddEventHandler(func(evt any) {
		if _, ok := evt.(*events.NotifyAccountReachoutTimelock); ok {
			notified++
		}
	})
	env.notifyTimelock(true, unixJSON(until))
	env.notifyTimelock(true, unixJSON(until))
	env.notifyCap("FIRST_WARNING", until, 1)
	if notified != 2 {
		t.Fatalf("original event dispatched %d times", notified)
	}
	if len(env.updates) != 2 {
		t.Fatalf("expected 2 updates, got %d", len(env.updates))
	}
	first, second := <-env.updates, <-env.updates
	if !first.Timelock.Active || first.Timelock.EnforcementType != "DEFAULT" || first.Cap.Known {
		t.Fatalf("unexpected update %+v", first)
	}
	if second != env.cli.NewChatRestriction() || second.Cap.Status != types.NewChatCapFirstWarning || second.Cap.Used != 200 {
		t.Fatalf("unexpected update %+v", second)
	}
	env.cli.dispatchEvent(&events.LoggedOut{})
	if state := <-env.updates; state != (types.NewChatRestriction{}) {
		t.Fatalf("state kept after logout: %+v", state)
	}
}

func TestNewChatGuardDisabled(t *testing.T) {
	env := newGuardEnv(t, nil)
	env.notifyTimelock(true, unixJSON(time.Now().Add(time.Hour)))
	env.notifyCap("CAPPED", time.Now().Add(time.Hour), 1)
	env.cli.dispatchEvent(&events.Connected{})
	env.expectSent(guardPN, guardText)
	before := env.frames.Load()
	if err := env.send(guardPN, guardText, 463); err == nil || err.Error() != "server returned error 463" {
		t.Fatalf("unexpected error %v", err)
	}
	time.Sleep(30 * time.Millisecond)
	if sent := env.frames.Load() - before; sent != 1 {
		t.Fatalf("%d frames sent", sent)
	}
	if len(env.updates) != 0 || env.cli.NewChatRestriction() != (types.NewChatRestriction{}) {
		t.Fatal("disabled guard has a state")
	}
}
