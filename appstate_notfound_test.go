// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

package whatsmeow

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"go.mau.fi/whatsmeow/appstate"
	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/proto/waServerSync"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	waLog "go.mau.fi/whatsmeow/util/log"
)

var asKeyID = []byte{0, 0, 0, 0, 0xcb, 0x38}

type asStore struct {
	*store.NoopStore
	lock     sync.Mutex
	key      store.AppStateSyncKey
	versions map[string]uint64
	hashes   map[string][128]byte
	macs     map[string][]byte
}

func newASStore() *asStore {
	return &asStore{
		NoopStore: &store.NoopStore{},
		key:       store.AppStateSyncKey{Data: bytes.Repeat([]byte{7}, 32), Fingerprint: []byte{1}, Timestamp: 1},
		versions:  map[string]uint64{},
		hashes:    map[string][128]byte{},
		macs:      map[string][]byte{},
	}
}

func (s *asStore) GetAppStateSyncKey(_ context.Context, id []byte) (*store.AppStateSyncKey, error) {
	if !bytes.Equal(id, asKeyID) {
		return nil, nil
	}
	key := s.key
	return &key, nil
}

func (s *asStore) GetLatestAppStateSyncKeyID(context.Context) ([]byte, error) { return asKeyID, nil }

func (s *asStore) PutAppStateVersion(_ context.Context, name string, version uint64, hash [128]byte) error {
	s.lock.Lock()
	defer s.lock.Unlock()
	s.versions[name], s.hashes[name] = version, hash
	return nil
}

func (s *asStore) GetAppStateVersion(_ context.Context, name string) (uint64, [128]byte, error) {
	s.lock.Lock()
	defer s.lock.Unlock()
	return s.versions[name], s.hashes[name], nil
}

func (s *asStore) DeleteAppStateVersion(_ context.Context, name string) error {
	s.lock.Lock()
	defer s.lock.Unlock()
	delete(s.versions, name)
	delete(s.hashes, name)
	for k := range s.macs {
		if len(k) > len(name) && k[:len(name)+1] == name+"/" {
			delete(s.macs, k)
		}
	}
	return nil
}

func (s *asStore) PutAppStateMutationMACs(_ context.Context, name string, _ uint64, mutations []store.AppStateMutationMAC) error {
	s.lock.Lock()
	defer s.lock.Unlock()
	for _, m := range mutations {
		s.macs[name+"/"+string(m.IndexMAC)] = m.ValueMAC
	}
	return nil
}

func (s *asStore) DeleteAppStateMutationMACs(_ context.Context, name string, indexMACs [][]byte) error {
	s.lock.Lock()
	defer s.lock.Unlock()
	for _, im := range indexMACs {
		delete(s.macs, name+"/"+string(im))
	}
	return nil
}

func (s *asStore) GetAppStateMutationMAC(_ context.Context, name string, indexMAC []byte) ([]byte, error) {
	s.lock.Lock()
	defer s.lock.Unlock()
	return s.macs[name+"/"+string(indexMAC)], nil
}

// asServer answers the app state IQs. uploads is the error code for each patch upload in order (0 = accepted).
type asServer struct {
	t         *testing.T
	lock      sync.Mutex
	uploads   []int
	fetch404  bool
	snap404   int
	snapshot  []byte
	calls     []string
	snapshots int
}

func (srv *asServer) iq(_ context.Context, query infoQuery) (*waBinary.Node, error) {
	srv.lock.Lock()
	defer srv.lock.Unlock()
	collection := query.Content.([]waBinary.Node)[0].Content.([]waBinary.Node)[0]
	name := collection.Attrs["name"]
	version := collection.Attrs["version"]
	reply := waBinary.Node{Tag: "collection", Attrs: waBinary.Attrs{"name": name}}
	notFound := []waBinary.Node{{Tag: "error", Attrs: waBinary.Attrs{"code": "404", "text": "item-not-found"}}}
	_, hasPatch := collection.GetOptionalChildByTag("patch")
	switch {
	case hasPatch:
		srv.calls = append(srv.calls, fmt.Sprintf("upload v%v", version))
		code := 0
		if len(srv.uploads) > 0 {
			code, srv.uploads = srv.uploads[0], srv.uploads[1:]
		}
		if code == 404 {
			reply.Attrs["type"], reply.Content = "error", notFound
		}
	case collection.Attrs["return_snapshot"] == true:
		srv.snapshots++
		srv.calls = append(srv.calls, "snapshot")
		if version != nil {
			srv.t.Errorf("snapshot request carried a version")
		}
		if srv.snap404 > 0 {
			srv.snap404--
			reply.Attrs["type"], reply.Content = "error", notFound
			break
		}
		reply.Content = []waBinary.Node{{Tag: "patches", Content: []waBinary.Node{{Tag: "patch", Content: srv.snapshot}}}}
	default:
		srv.calls = append(srv.calls, fmt.Sprintf("fetch v%v", version))
		if srv.fetch404 {
			srv.fetch404 = false
			reply.Attrs["type"], reply.Content = "error", notFound
		}
	}
	return &waBinary.Node{Tag: "iq", Content: []waBinary.Node{{Tag: "sync", Content: []waBinary.Node{reply}}}}, nil
}

// serverPatch builds a valid v1 patch of the collection, standing in for the snapshot the server returns.
func serverPatch(t *testing.T, st *asStore) []byte {
	device := *store.NoopDevice
	scratch := newASStore()
	scratch.key = st.key
	device.SetAllStores(scratch)
	proc := appstate.NewProcessor(&device, waLog.Noop)
	other := types.NewJID("15550000009", types.DefaultUserServer)
	raw, err := proc.EncodePatch(context.Background(), asKeyID, appstate.HashState{}, appstate.BuildMarkChatAsRead(other, true, time.Time{}, nil))
	if err != nil {
		t.Fatal(err)
	}
	var patch waServerSync.SyncdPatch
	if err = proto.Unmarshal(raw, &patch); err != nil {
		t.Fatal(err)
	}
	patch.Version = &waServerSync.SyncdVersion{Version: proto.Uint64(1)}
	raw, _ = proto.Marshal(&patch)
	return raw
}

func newASClient(t *testing.T, resync bool, uploads ...int) (*Client, *asStore, *asServer) {
	st := newASStore()
	st.versions[string(appstate.WAPatchRegularLow)] = 1283
	device := *store.NoopDevice
	device.ID = &guardOwnPN
	device.SetAllStores(st)
	cli := NewClient(&device, waLog.Noop)
	cli.ResyncAppStateOnNotFound = resync
	srv := &asServer{t: t, uploads: uploads, snapshot: serverPatch(t, st)}
	cli.appStateIQ = srv.iq
	return cli, st, srv
}

var asChat = types.NewJID("15550000002", types.DefaultUserServer)

func markRead(cli *Client) error {
	return cli.SendAppState(context.Background(), appstate.BuildMarkChatAsRead(asChat, true, time.Time{}, nil))
}

func assertCalls(t *testing.T, srv *asServer, want ...string) {
	t.Helper()
	if fmt.Sprint(srv.calls) != fmt.Sprint(want) {
		t.Fatalf("calls = %v, want %v", srv.calls, want)
	}
}

func TestSendAppStateNotFoundResyncsAndRetries(t *testing.T) {
	cli, st, srv := newASClient(t, true, 404, 0)
	if err := markRead(cli); err != nil {
		t.Fatal(err)
	}
	assertCalls(t, srv, "upload v1283", "snapshot", "upload v1", "fetch v1")
	if v, _, _ := st.GetAppStateVersion(context.Background(), string(appstate.WAPatchRegularLow)); v != 1 {
		t.Fatalf("version = %d, want 1", v)
	}
}

func TestSendAppStateNotFoundTwiceResyncsOnce(t *testing.T) {
	cli, _, srv := newASClient(t, true, 404, 404, 404)
	err := markRead(cli)
	if !errors.Is(err, ErrAppStateUpdate) {
		t.Fatalf("err = %v", err)
	}
	assertCalls(t, srv, "upload v1283", "snapshot", "upload v1")
	if err = markRead(cli); !errors.Is(err, ErrAppStateUpdate) {
		t.Fatalf("err = %v", err)
	}
	if srv.snapshots != 1 {
		t.Fatalf("snapshots = %d, want 1 within the cooldown", srv.snapshots)
	}
}

func TestSendAppStateNotFoundWithoutOption(t *testing.T) {
	cli, _, srv := newASClient(t, false, 404)
	if err := markRead(cli); !errors.Is(err, ErrAppStateUpdate) {
		t.Fatalf("err = %v", err)
	}
	assertCalls(t, srv, "upload v1283")
}

func TestSendAppStateConcurrentNotFoundResyncsOnce(t *testing.T) {
	cli, _, srv := newASClient(t, true, 404, 404, 0, 0)
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- markRead(cli)
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Errorf("err = %v (calls %v)", err, srv.calls)
		}
	}
	if srv.snapshots != 1 {
		t.Fatalf("snapshots = %d, want 1 (calls %v)", srv.snapshots, srv.calls)
	}
}

func TestFetchAppStateNotFoundDownloadsSnapshot(t *testing.T) {
	cli, st, srv := newASClient(t, true)
	srv.fetch404 = true
	if err := cli.FetchAppState(context.Background(), appstate.WAPatchRegularLow, false, false); err != nil {
		t.Fatal(err)
	}
	assertCalls(t, srv, "fetch v1283", "snapshot")
	if v, _, _ := st.GetAppStateVersion(context.Background(), string(appstate.WAPatchRegularLow)); v != 1 {
		t.Fatalf("version = %d, want 1", v)
	}
}

func TestFetchAppStateNotFoundWithoutOptionIsIgnored(t *testing.T) {
	cli, st, srv := newASClient(t, false)
	srv.fetch404 = true
	if err := cli.FetchAppState(context.Background(), appstate.WAPatchRegularLow, false, false); err != nil {
		t.Fatal(err)
	}
	assertCalls(t, srv, "fetch v1283")
	if v, _, _ := st.GetAppStateVersion(context.Background(), string(appstate.WAPatchRegularLow)); v != 1283 {
		t.Fatalf("version = %d, want 1283", v)
	}
}

func TestSendAppStateAfterFailedResyncSyncsBeforeUploading(t *testing.T) {
	cli, st, srv := newASClient(t, true, 404, 0)
	srv.snap404 = 1
	if err := markRead(cli); !errors.Is(err, ErrAppStateUpdate) {
		t.Fatalf("err = %v", err)
	}
	if err := markRead(cli); err != nil {
		t.Fatal(err)
	}
	assertCalls(t, srv, "upload v1283", "snapshot", "snapshot", "upload v1", "fetch v1")
	if v, _, _ := st.GetAppStateVersion(context.Background(), string(appstate.WAPatchRegularLow)); v != 1 {
		t.Fatalf("version = %d, want 1", v)
	}
}
