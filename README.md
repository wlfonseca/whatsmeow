# whatsmeow
[![Go Reference](https://pkg.go.dev/badge/go.mau.fi/whatsmeow.svg)](https://pkg.go.dev/go.mau.fi/whatsmeow)

whatsmeow is a Go library for the WhatsApp web multidevice API.

## Discussion
Matrix room: [#whatsmeow:maunium.net](https://matrix.to/#/#whatsmeow:maunium.net)

For questions about the WhatsApp protocol (like how to send a specific type of
message), you can also use the [WhatsApp protocol Q&A] section on GitHub
discussions.

[WhatsApp protocol Q&A]: https://github.com/tulir/whatsmeow/discussions/categories/whatsapp-protocol-q-a

## Usage
The [godoc](https://pkg.go.dev/go.mau.fi/whatsmeow) includes docs for all methods and event types.
There's also a [simple example](https://pkg.go.dev/go.mau.fi/whatsmeow#example-package) at the top.

## Features
Most core features are already present:

* Sending messages to private chats and groups (both text and media)
* Receiving all messages
* Managing groups and receiving group change events
* Joining via invite messages, using and creating invite links
* Sending and receiving typing notifications
* Sending and receiving delivery and read receipts
* Reading and writing app state (contact list, chat pin/mute status, etc)
* Sending and handling retry receipts if message decryption fails
* Sending status messages (experimental, may not work for large contact lists)

* Holding back messages to new people while the account is restricted (optional, see below)

Things that are not yet implemented:

* Sending broadcast list messages (this is not supported on WhatsApp web either)
* Calls

### New chat guard
WhatsApp may temporarily lock an account from messaging new people (reachout
timelock, server error 463) and limits how many new chats it can start per cycle
(server error 475). WhatsApp web stops such messages before sending them. To get
the same behavior, enable the guard before connecting. It's disabled by default.

```go
cli.EnableNewChatGuard(whatsmeow.NewChatGuardOptions{
	// Optional: let the message through if your database says they wrote recently.
	HasRecentMessageFrom: func(ctx context.Context, lid, pn types.JID, since time.Time) (bool, error) {
		return db.HasIncomingMessage(ctx, lid, pn, since)
	},
})

_, err := cli.SendMessage(ctx, to, msg)
var locked *whatsmeow.NewChatLockedError
if errors.As(err, &locked) {
	// Not sent. locked.Reason is "timelock" or "capped", locked.Until is the deadline.
}
```

* `cli.NewChatRestriction()` returns the last known state, including the quota
  usage and the warning levels, which never block anything.
* `events.NewChatRestrictionUpdate` is emitted when that state changes. Nothing is
  emitted when a lock just expires, so use the deadlines in the state.
* Only messages to people without a valid privacy token (tctoken) are blocked.
  Whoever wrote since the client started is let through, and so is everyone while
  the state is unknown. The check only uses stored data, it never sends anything.
* Enterprise and support accounts, which WhatsApp web exempts, can't be recognized
  by the library. Return true in the callback for them.
