package whatsmeow

import (
	"context"
	"errors"
	"strconv"
	"sync/atomic"

	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/wam"
)

// WAMOptions configures the optional WAM telemetry (the w:stats uploads the WhatsApp Web client makes).
type WAMOptions struct {
	// Sequence persists the buffer sequence number across restarts. Required.
	Sequence wam.SequenceStore
	// Globals override or add global attributes on top of the defaults derived from store.BaseClientPayload.
	Globals map[uint16]any
}

type wamState struct {
	rec atomic.Pointer[wam.Recorder]
}

// EnableWAM turns on telemetry. It is off by default and does nothing until called.
// Events: E2eMessageSend (per ciphertext produced) and E2eMessageRecv (per ciphertext received), sampled like the web client.
func (cli *Client) EnableWAM(opts WAMOptions) error {
	if opts.Sequence == nil {
		return errors.New("whatsmeow: WAMOptions.Sequence is required")
	}
	version := store.GetWAVersion()
	globals := map[uint16]any{
		wam.GlobalAppVersion:       version.String(),
		wam.GlobalWebcRevision:     int64(version[2]),
		wam.GlobalPlatform:         wam.PlatformWebClient,
		wam.GlobalAppBuild:         wam.AppBuildRelease,
		wam.GlobalAppIsBetaRelease: false,
		wam.GlobalWebcEnv:          wam.WebcEnvProd,
		wam.GlobalWebcWebPlatform:  wam.WebcWebPlatformWeb,
		wam.GlobalDeviceClassif:    wam.DeviceClassifDesktop,
	}
	for k, v := range opts.Globals {
		globals[k] = v
	}
	rec, err := wam.New(wam.Config{
		Globals:  globals,
		Sequence: opts.Sequence,
		Upload:   cli.uploadWAM,
		Logf:     func(f string, a ...any) { cli.Log.Debugf(f, a...) },
	})
	if err != nil {
		return err
	}
	if old := cli.wam.rec.Swap(rec); old != nil {
		old.Close(context.Background())
	}
	return nil
}

// DisableWAM flushes and turns telemetry off.
func (cli *Client) DisableWAM(ctx context.Context) {
	if old := cli.wam.rec.Swap(nil); old != nil {
		old.Close(ctx)
	}
}

func (cli *Client) uploadWAM(ctx context.Context, buffer []byte, unixTime int64) error {
	if !cli.IsConnected() || !cli.IsLoggedIn() {
		return &wam.UploadError{Code: 503, Text: "not connected"}
	}
	_, err := cli.sendIQ(ctx, wamUploadQuery(buffer, unixTime))
	var iqErr *IQError
	switch {
	case err == nil:
		cli.Log.Infof("wam: w:stats accepted (%d bytes)", len(buffer))
		return nil
	case errors.As(err, &iqErr):
		cli.Log.Warnf("wam: w:stats refused: %d %s", iqErr.Code, iqErr.Text)
		return &wam.UploadError{Code: iqErr.Code, Text: iqErr.Text}
	}
	cli.Log.Warnf("wam: w:stats failed: %v", err)
	return &wam.UploadError{Code: 503, Text: err.Error()}
}

func (cli *Client) wamCommit(ev func() (wam.Event, bool)) {
	rec := cli.wam.rec.Load()
	if rec == nil {
		return
	}
	if e, ok := ev(); ok {
		rec.Commit(e)
	}
}

func wamDestination(chat types.JID) int {
	switch {
	case chat == types.StatusBroadcastJID:
		return wam.DestinationStatus
	case chat.Server == types.GroupServer:
		return wam.DestinationGroup
	case chat.Server == types.BroadcastServer:
		return wam.DestinationList
	case chat.Server == types.NewsletterServer:
		return wam.DestinationChannel
	}
	return wam.DestinationIndividual
}

func wamDevice(own, ownLID, jid types.JID) int {
	mine := jid.User == own.User || (ownLID.User != "" && jid.User == ownLID.User)
	if jid.Device != 0 {
		if mine {
			return wam.DeviceMyCompanion
		}
		return wam.DeviceOtherCompanion
	}
	if mine {
		return wam.DeviceMyPrimary
	}
	return wam.DeviceOtherPrimary
}

// wamSent records one ciphertext produced for a recipient device (called by encryptMessageForDevice).
type wamChatKey struct{}

// wamWithChat remembers the chat a message goes to, so the ciphertexts made for it are reported with the right destination.
func wamWithChat(ctx context.Context, chat types.JID) context.Context {
	return context.WithValue(ctx, wamChatKey{}, chat)
}

func (cli *Client) wamSent(ctx context.Context, to types.JID, encAttrs waBinary.Attrs, err error) {
	cli.wamCommit(func() (wam.Event, bool) {
		typ, _ := encAttrs["type"].(string)
		ct, ok := wam.CiphertextType(typ)
		media, _ := encAttrs["mediatype"].(string)
		mt, mok := wam.MediaType(media)
		if !ok || !mok {
			return wam.Event{}, false
		}
		retry := 0
		if c, ok := encAttrs["count"].(string); ok {
			retry, _ = strconv.Atoi(c)
		}
		p := wam.SendParams{
			CiphertextType: ct,
			Destination:    wamSendDestination(ctx),
			ReceiverDevice: wamDevice(cli.getOwnID(), cli.getOwnLID(), to),
			IsLid:          to.Server == types.HiddenUserServer,
			RetryCount:     retry,
			MediaType:      mt,
			Success:        err == nil,
		}
		if err != nil {
			p.FailureReason = wamFailure(err)
		}
		return wam.E2eMessageSend(p), true
	})
}

// wamReceived records one received ciphertext, decrypted or not (called by handleEncryptedMessage).
func (cli *Client) wamReceived(info *types.MessageInfo, child *waBinary.Node, retryCount int, err error) {
	cli.wamCommit(func() (wam.Event, bool) {
		ag := child.AttrGetter()
		ct, ok := wam.CiphertextType(ag.OptionalString("type"))
		mt, mok := wam.MediaType(ag.OptionalString("mediatype"))
		if !ok || !mok {
			return wam.Event{}, false
		}
		p := wam.RecvParams{
			CiphertextType: ct,
			Destination:    wamDestination(info.Chat),
			SenderDevice:   wamDevice(cli.getOwnID(), cli.getOwnLID(), info.Sender),
			IsLid:          info.Sender.Server == types.HiddenUserServer,
			RetryCount:     retryCount,
			MediaType:      mt,
			Success:        err == nil,
		}
		if err != nil {
			p.FailureReason = wamFailure(err)
		}
		return wam.E2eMessageRecv(p), true
	})
}

// wamUploadQuery is the w:stats IQ of the web client (WASmaxStatsSendBufferRequest): <add t="…">buffer</add>.
func wamUploadQuery(buffer []byte, unixTime int64) infoQuery {
	return infoQuery{
		Namespace: "w:stats",
		Type:      iqSet,
		To:        types.ServerJID,
		Content: []waBinary.Node{{
			Tag:     "add",
			Attrs:   waBinary.Attrs{"t": strconv.FormatInt(unixTime, 10)},
			Content: buffer,
		}},
	}
}

func wamSendDestination(ctx context.Context) int {
	if chat, ok := ctx.Value(wamChatKey{}).(types.JID); ok {
		return wamDestination(chat)
	}
	return wam.DestinationIndividual
}
