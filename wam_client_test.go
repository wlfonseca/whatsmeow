package whatsmeow

import (
	"context"
	"errors"
	"testing"
	"time"

	"go.mau.fi/libsignal/signalerror"

	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/wam"
)

func TestWAMUploadQueryShape(t *testing.T) {
	q := wamUploadQuery([]byte("WAM\x05"), 1797567598)
	if q.Namespace != "w:stats" || q.Type != iqSet || q.To != types.ServerJID {
		t.Fatalf("iq: %+v", q)
	}
	add := q.Content.([]waBinary.Node)[0]
	if add.Tag != "add" || add.Attrs["t"] != "1797567598" {
		t.Fatalf("add: %+v", add)
	}
	if _, ok := add.Content.([]byte); !ok {
		t.Fatalf("o conteúdo tem de ser bytes crus, não %T", add.Content)
	}
	node := waBinary.Node{Tag: "iq", Attrs: waBinary.Attrs{"xmlns": q.Namespace, "type": string(q.Type), "to": q.To, "id": "1"}, Content: q.Content}
	if _, err := waBinary.Marshal(node); err != nil {
		t.Fatalf("o nó não codifica: %v", err)
	}
}

func TestWAMDisabledByDefault(t *testing.T) {
	cli := &Client{}
	cli.wamSent(context.Background(), types.NewJID("5511999999999", types.DefaultUserServer), waBinary.Attrs{"type": "msg"}, nil)
	if cli.wam.rec.Load() != nil {
		t.Fatal("telemetria ligada sem EnableWAM")
	}
}

func TestEnableWAMRequiresSequence(t *testing.T) {
	if err := (&Client{}).EnableWAM(WAMOptions{}); err == nil {
		t.Fatal("sem Sequence deveria falhar")
	}
}

func TestWAMEventsReachUploader(t *testing.T) {
	cli := &Client{}
	got := make(chan []byte, 4)
	rec, err := wam.New(wam.Config{
		Globals:  map[uint16]any{wam.GlobalPlatform: wam.PlatformWebClient},
		Sequence: &wam.MemorySequence{},
		Upload:   func(_ context.Context, b []byte, _ int64) error { got <- b; return nil },
		Rand:     func() float64 { return 0 },
	})
	if err != nil {
		t.Fatal(err)
	}
	cli.wam.rec.Store(rec)
	cli.wamSent(context.Background(), types.NewJID("5511999999999", types.DefaultUserServer), waBinary.Attrs{"type": "pkmsg", "v": "2"}, nil)
	cli.wamSent(context.Background(), types.NewJID("5511999999999", types.DefaultUserServer), waBinary.Attrs{"type": "msg", "mediatype": "tipo_raro"}, nil) // não mapeado: não vira evento
	rec.Flush(context.Background())
	select {
	case b := <-got:
		if string(b[:3]) != "WAM" {
			t.Fatalf("buffer sem cabeçalho: %x", b[:8])
		}
	case <-time.After(2 * time.Second):
		t.Fatal("nada foi enviado")
	}
}

func TestWAMFailureMapping(t *testing.T) {
	if r := wamFailure(signalerror.ErrUntrustedIdentity); r == nil || *r != wam.FailureUntrustedIdentity {
		t.Fatalf("untrusted: %v", r)
	}
	if r := wamFailure(ErrNoSession); r == nil || *r != wam.FailureNoSession {
		t.Fatalf("no session: %v", r)
	}
	if wamFailure(errors.New("outro")) != nil {
		t.Fatal("erro desconhecido não vira motivo")
	}
}

func TestWAMDestinationAndDevice(t *testing.T) {
	cases := map[string]int{
		types.NewJID("123", types.DefaultUserServer).String(): wam.DestinationIndividual,
		types.NewJID("123-456", types.GroupServer).String():   wam.DestinationGroup,
		types.StatusBroadcastJID.String():                     wam.DestinationStatus,
	}
	for s, want := range cases {
		j, _ := types.ParseJID(s)
		if got := wamDestination(j); got != want {
			t.Errorf("%s: %d, esperado %d", s, got, want)
		}
	}
	own := types.NewJID("5511", types.DefaultUserServer)
	if wamDevice(own, types.EmptyJID, types.NewADJID("5511", 0, 3)) != wam.DeviceMyCompanion {
		t.Error("meu aparelho companheiro")
	}
	if wamDevice(own, types.EmptyJID, types.NewJID("5522", types.DefaultUserServer)) != wam.DeviceOtherPrimary {
		t.Error("celular de outra pessoa")
	}
}

func TestWAMSendDestinationFromChat(t *testing.T) {
	if wamSendDestination(context.Background()) != wam.DestinationIndividual {
		t.Error("sem chat: individual")
	}
	g := types.NewJID("123-456", types.GroupServer)
	if wamSendDestination(wamWithChat(context.Background(), g)) != wam.DestinationGroup {
		t.Error("grupo")
	}
	if wamSendDestination(wamWithChat(context.Background(), types.StatusBroadcastJID)) != wam.DestinationStatus {
		t.Error("status")
	}
}

func TestWAMDeviceRecognizesOwnLID(t *testing.T) {
	own := types.NewJID("5511", types.DefaultUserServer)
	ownLID := types.NewJID("9999", types.HiddenUserServer)
	if wamDevice(own, ownLID, types.NewJID("9999", types.HiddenUserServer)) != wam.DeviceMyPrimary {
		t.Error("meu próprio LID é meu aparelho principal")
	}
	if wamDevice(own, ownLID, types.NewADJID("9999", 0, 2)) != wam.DeviceMyCompanion {
		t.Error("companheiro com meu LID")
	}
}
