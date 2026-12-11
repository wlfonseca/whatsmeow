package whatsmeow

import (
	"context"
	"testing"
	"time"

	"go.mau.fi/libsignal/groups"
	"go.mau.fi/libsignal/protocol"

	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"go.mau.fi/whatsmeow/util/keys"
)

type memSenderKeys map[string][]byte

func (m memSenderKeys) PutSenderKey(_ context.Context, group, user string, session []byte) error {
	m[group+"|"+user] = session
	return nil
}

func (m memSenderKeys) GetSenderKey(_ context.Context, group, user string) ([]byte, error) {
	return m[group+"|"+user], nil
}

type processedEventBuffer struct{ store.EventBuffer }

func (processedEventBuffer) GetBufferedEvent(context.Context, [32]byte) (*store.BufferedEvent, error) {
	return &store.BufferedEvent{InsertTime: time.Now()}, nil
}

// groupMessage returns a client that can decrypt the returned group ciphertext exactly once.
func groupMessage(t *testing.T, chat, sender types.JID) (*Client, []byte) {
	t.Helper()
	ctx := context.Background()
	name := protocol.NewSenderKeyName(chat.String(), sender.SignalAddress())

	senderDev := &store.Device{SenderKeys: memSenderKeys{}}
	senderBuilder := groups.NewGroupSessionBuilder(senderDev, pbSerializer)
	skdm, err := senderBuilder.Create(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	encrypted, err := groups.NewGroupCipher(senderBuilder, name, senderDev).Encrypt(ctx, padMessage([]byte{}))
	if err != nil {
		t.Fatal(err)
	}

	dev := &store.Device{
		SenderKeys:   memSenderKeys{},
		IdentityKey:  keys.NewKeyPair(),
		SignedPreKey: keys.NewKeyPair().CreateSignedPreKey(1),
	}
	err = groups.NewGroupSessionBuilder(dev, pbSerializer).Process(ctx, name, skdm)
	if err != nil {
		t.Fatal(err)
	}
	cli := NewClient(dev, nil)
	cli.SynchronousAck = true
	return cli, encrypted.(*protocol.SenderKeyMessage).SignedSerialize()
}

func TestDecryptMessagesRetryOnOldCounter(t *testing.T) {
	sender := types.NewJID("111", types.HiddenUserServer)
	group := types.NewJID("123-456", types.GroupServer)

	for _, tc := range []struct {
		name             string
		chat             types.JID
		alreadyProcessed bool
		wantRetries      int
		wantEvents       int
	}{
		{name: "old counter asks for retry", chat: group, wantRetries: 1, wantEvents: 1},
		{name: "already processed is ignored", chat: group, alreadyProcessed: true},
		{name: "old counter in status is ignored", chat: types.StatusBroadcastJID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			cli, ciphertext := groupMessage(t, tc.chat, sender)
			info := &types.MessageInfo{
				MessageSource: types.MessageSource{Chat: tc.chat, Sender: sender, IsGroup: true},
				ID:            "MSGID",
			}
			node := &waBinary.Node{
				Tag:   "message",
				Attrs: waBinary.Attrs{"id": info.ID, "from": tc.chat, "participant": sender, "t": "1"},
				Content: []waBinary.Node{{
					Tag:     "enc",
					Attrs:   waBinary.Attrs{"type": "skmsg", "v": "3"},
					Content: ciphertext,
				}},
			}
			// Consume the message key, so decrypting again is a real ErrOldCounter.
			child := node.GetChildren()[0]
			if _, _, err := cli.decryptGroupMsg(ctx, &child, sender, tc.chat, time.Now()); err != nil {
				t.Fatal(err)
			}
			if tc.alreadyProcessed {
				cli.EnableDecryptedEventBuffer = true
				cli.Store.EventBuffer = processedEventBuffer{}
			}
			var undecryptable int
			cli.AddEventHandler(func(evt any) {
				if _, ok := evt.(*events.UndecryptableMessage); ok {
					undecryptable++
				}
			})

			cli.decryptMessages(ctx, info, node)

			if got := cli.messageRetries[info.ID]; got != tc.wantRetries {
				t.Errorf("retry receipts: got %d, want %d", got, tc.wantRetries)
			}
			if undecryptable != tc.wantEvents {
				t.Errorf("UndecryptableMessage events: got %d, want %d", undecryptable, tc.wantEvents)
			}
		})
	}
}
