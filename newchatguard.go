// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

package whatsmeow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

const (
	queryFetchReachoutTimelock = "23983697327930364"
	queryFetchNewChatCap       = "27910975521856601"

	newChatQueryInterval = 5 * time.Minute
	newChatQueryTimeout  = 30 * time.Second
	// Used when an active timelock comes without an end time, same as WhatsApp web.
	newChatTimelockDefault = 60 * time.Second

	newChatRefusedCode = 463
	newChatCappedCode  = 475
)

// ErrNewChatLocked is matched (with errors.Is) by the errors SendMessage returns when the new chat guard
// blocked a message. Use errors.As with *NewChatLockedError to get the details.
var ErrNewChatLocked = errors.New("new chat locked by client")

// NewChatLockedError means that the message was not sent to the server, because the account is currently
// not allowed to start new chats and the recipient has no valid privacy token.
type NewChatLockedError struct {
	Reason types.NewChatLockReason
	Until  time.Time
}

func (err *NewChatLockedError) Error() string {
	return fmt.Sprintf("%v (%s until %s)", ErrNewChatLocked, err.Reason, err.Until.UTC().Format(time.RFC3339))
}

func (err *NewChatLockedError) Unwrap() error {
	return ErrNewChatLocked
}

// NewChatGuardOptions contains the optional parameters of Client.EnableNewChatGuard.
type NewChatGuardOptions struct {
	// HasRecentMessageFrom lets the application tell that the recipient has messaged this account since the
	// given time, in which case the message is sent even without a privacy token. It can also be used to allow
	// recipients the library can't recognize, like enterprise and support accounts.
	//
	// lid or pn is empty if the mapping isn't known. It's only called when the message would otherwise be blocked.
	// Errors also let the message through. The function must honor the context and return quickly.
	HasRecentMessageFrom func(ctx context.Context, lid, pn types.JID, since time.Time) (bool, error)
}

// EnableNewChatGuard makes the client follow the new chat restrictions of the account like WhatsApp web does.
// It must be called before connecting. The guard is disabled by default.
//
// WhatsApp can temporarily lock an account from messaging new people (reachout timelock) and limits the number
// of new chats per cycle (capping). When enabled, the client fetches both states after connecting and after the
// server refuses a message with error 463 or 475, listens to the change notifications and, while a restriction
// is in force, SendMessage fails with a *NewChatLockedError before sending a message to a person who hasn't
// given this account a valid privacy token and hasn't written since the client started.
//
// Groups, broadcasts, newsletters, bots, the account itself, peer messages and messages that act on an existing
// one (reactions, edits, revokes, votes, etc) are never blocked. Unknown states and errors never block either.
//
// See NewChatRestriction and events.NewChatRestrictionUpdate for showing the state to the user.
func (cli *Client) EnableNewChatGuard(opts NewChatGuardOptions) {
	cli.newChatGuard = &newChatGuard{
		cli:       cli,
		opts:      opts,
		query:     cli.sendMexIQ,
		now:       time.Now,
		lastQuery: make(map[string]time.Time),
		wrote:     make(map[types.JID]time.Time),
	}
}

// NewChatRestriction returns the last known state of the new chat restrictions.
// It's always empty if the guard hasn't been enabled with EnableNewChatGuard.
func (cli *Client) NewChatRestriction() types.NewChatRestriction {
	if cli == nil {
		return types.NewChatRestriction{}
	}
	return cli.newChatGuard.current()
}

// newChatGuard methods called from outside this file must accept a nil receiver (guard disabled).
type newChatGuard struct {
	cli   *Client
	opts  NewChatGuardOptions
	query func(ctx context.Context, queryID string, variables any) (json.RawMessage, error)
	now   func() time.Time

	lock       sync.Mutex
	state      types.NewChatRestriction
	capSentAt  int64
	timelockID uint64 // Incremented on changes, to drop query responses older than a notification.
	capID      uint64
	lastQuery  map[string]time.Time
	wrote      map[types.JID]time.Time
	lastPrune  time.Time

	emitLock sync.Mutex
	emitted  types.NewChatRestriction
}

func (g *newChatGuard) current() types.NewChatRestriction {
	if g == nil {
		return types.NewChatRestriction{}
	}
	g.lock.Lock()
	defer g.lock.Unlock()
	return g.state
}

// check returns an error if the message must not be sent now.
// It only uses locally stored data.
func (g *newChatGuard) check(ctx context.Context, to types.JID, message *waE2E.Message, peer bool) error {
	if g == nil || peer {
		return nil
	}
	reason, until := g.current().LockedAt(g.now())
	if reason == "" || !g.isOtherPerson(to) || actsOnExistingMessage(message) {
		return nil
	}
	lid, pn, err := g.knownJIDs(ctx, to)
	if err != nil {
		g.cli.Log.Warnf("Not applying new chat lock, failed to get LID mapping: %v", err)
		return nil
	} else if g.hasWritten(lid, pn) {
		return nil
	}
	token, err := g.cli.ensureTCToken(ctx, to)
	if err != nil {
		g.cli.Log.Warnf("Not applying new chat lock, failed to get privacy token: %v", err)
		return nil
	} else if len(token) > 0 {
		return nil
	}
	if g.opts.HasRecentMessageFrom != nil {
		wrote, err := g.opts.HasRecentMessageFrom(ctx, lid, pn, currentTCTokenCutoffTimestamp())
		if err != nil {
			g.cli.Log.Warnf("Not applying new chat lock, failed to check recent messages: %v", err)
		}
		if wrote || err != nil {
			return nil
		}
	}
	return &NewChatLockedError{Reason: reason, Until: until}
}

// knownJIDs returns both addresses of a person. One of them is empty if the mapping isn't stored.
func (g *newChatGuard) knownJIDs(ctx context.Context, jid types.JID) (lid, pn types.JID, err error) {
	if jid.Server == types.HiddenUserServer {
		lid = jid
		pn, err = g.cli.Store.LIDs.GetPNForLID(ctx, jid)
	} else {
		pn = jid
		lid, err = g.cli.Store.LIDs.GetLIDForPN(ctx, jid)
	}
	return
}

func (g *newChatGuard) isOtherPerson(jid types.JID) bool {
	return shouldSendTCTokenInChatAction(jid) && jid.User != g.cli.getOwnID().User && jid.User != g.cli.getOwnLID().User
}

func actsOnExistingMessage(message *waE2E.Message) bool {
	msg := events.UnwrapMessage(message)
	return msg.GetProtocolMessage() != nil || // revokes, edits, disappearing timer
		message.GetEditedMessage() != nil ||
		msg.GetReactionMessage() != nil || msg.GetEncReactionMessage() != nil ||
		msg.GetPollUpdateMessage() != nil || msg.GetEncEventResponseMessage() != nil ||
		msg.GetPinInChatMessage() != nil || msg.GetKeepInChatMessage() != nil ||
		msg.GetSecretEncryptedMessage() != nil
}

// refused handles the error code in the response to a sent message.
func (g *newChatGuard) refused(code int) {
	if g == nil || (code != newChatRefusedCode && code != newChatCappedCode) {
		return
	}
	if code == newChatCappedCode {
		g.lock.Lock()
		// Like WhatsApp web: only if the cycle is already known.
		if g.state.Cap.Known {
			g.state.Cap.Status = types.NewChatCapCapped
			g.capID++
		}
		g.lock.Unlock()
		go g.emit()
	}
	g.refresh("refused")
}

// observe is called with every event the client dispatches.
func (g *newChatGuard) observe(evt any) {
	if g == nil {
		return
	}
	switch evt := evt.(type) {
	case *events.Connected:
		g.refresh("connected")
	case *events.NotifyAccountReachoutTimelock:
		g.setTimelock(evt, nil)
		g.emit()
	case *events.Message:
		g.remember(&evt.Info)
	case *events.UndecryptableMessage:
		g.remember(&evt.Info)
	case *events.PairSuccess, *events.LoggedOut:
		g.lock.Lock()
		g.state = types.NewChatRestriction{}
		g.capSentAt = 0
		g.timelockID++
		g.capID++
		clear(g.lastQuery)
		clear(g.wrote)
		g.lock.Unlock()
		g.emit()
	}
}

func (g *newChatGuard) remember(info *types.MessageInfo) {
	if info.IsFromMe || info.IsGroup || !g.isOtherPerson(info.Chat) {
		return
	}
	cutoff := currentTCTokenCutoffTimestamp()
	if info.Timestamp.Before(cutoff) {
		return
	}
	g.lock.Lock()
	defer g.lock.Unlock()
	for _, jid := range []types.JID{info.Sender, info.SenderAlt} {
		if !jid.IsEmpty() && info.Timestamp.After(g.wrote[jid.ToNonAD()]) {
			g.wrote[jid.ToNonAD()] = info.Timestamp
		}
	}
	if now := g.now(); now.Sub(g.lastPrune) > tcTokenDBPruneInterval {
		g.lastPrune = now
		for jid, ts := range g.wrote {
			if ts.Before(cutoff) {
				delete(g.wrote, jid)
			}
		}
	}
}

func (g *newChatGuard) hasWritten(jids ...types.JID) bool {
	cutoff := currentTCTokenCutoffTimestamp()
	g.lock.Lock()
	defer g.lock.Unlock()
	for _, jid := range jids {
		if ts, ok := g.wrote[jid.ToNonAD()]; ok && !ts.Before(cutoff) {
			return true
		}
	}
	return false
}

// refresh queries both states in the background, at most once per reason in newChatQueryInterval.
func (g *newChatGuard) refresh(reason string) {
	g.lock.Lock()
	defer g.lock.Unlock()
	now := g.now()
	if last, ok := g.lastQuery[reason]; ok && now.Sub(last) < newChatQueryInterval {
		return
	}
	g.lastQuery[reason] = now
	go g.fetch(g.timelockID, g.capID)
}

// fetch keeps the previous state when a query fails.
func (g *newChatGuard) fetch(timelockID, capID uint64) {
	ctx, cancel := context.WithTimeout(g.cli.BackgroundEventCtx, newChatQueryTimeout)
	defer cancel()
	var timelock struct {
		Data *events.NotifyAccountReachoutTimelock `json:"xwa2_fetch_account_reachout_timelock"`
	}
	if err := g.fetchOne(ctx, queryFetchReachoutTimelock, map[string]any{}, &timelock); err != nil {
		g.cli.Log.Warnf("Failed to fetch reachout timelock: %v", err)
	} else if timelock.Data != nil {
		g.setTimelock(timelock.Data, &timelockID)
	}
	var capping struct {
		Data *newChatCapInfo `json:"xwa2_message_capping_info"`
	}
	variables := map[string]any{"input": map[string]any{"type": "INDIVIDUAL_NEW_CHAT_THREAD"}}
	if err := g.fetchOne(ctx, queryFetchNewChatCap, variables, &capping); err != nil {
		g.cli.Log.Warnf("Failed to fetch new chat cap: %v", err)
	} else if capping.Data != nil {
		g.setCap(capping.Data, &capID)
	}
	g.emit()
}

func (g *newChatGuard) fetchOne(ctx context.Context, queryID string, variables, into any) error {
	data, err := g.query(ctx, queryID, variables)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, into)
}

// setTimelock stores a new state. ifID is the version the state was requested at, nil for notifications.
func (g *newChatGuard) setTimelock(evt *events.NotifyAccountReachoutTimelock, ifID *uint64) {
	next := types.NewChatTimelock{Known: true, Active: evt.IsActive}
	if evt.IsActive {
		next.EnforcementType = evt.EnforcementType
		next.Until = evt.TimeEnforcementEnds.Time
		if next.Until.IsZero() || next.Until.Unix() <= 0 {
			next.Until, next.UntilAssumed = g.now().Add(newChatTimelockDefault), true
		}
	}
	g.lock.Lock()
	defer g.lock.Unlock()
	if ifID != nil && *ifID != g.timelockID {
		return
	}
	g.state.Timelock = next
	g.timelockID++
}

// newChatCapInfo is the same in the query response and in the notification.
type newChatCapInfo struct {
	Status     string       `json:"capping_status"`
	Used       looseInteger `json:"used_quota"`
	Total      looseInteger `json:"total_quota"`
	CycleStart looseInteger `json:"cycle_start_timestamp"`
	CycleEnd   looseInteger `json:"cycle_end_timestamp"`
	ServerSent looseInteger `json:"server_sent_timestamp"`
}

// looseInteger accepts numbers with or without quotes. Anything else is zero.
type looseInteger int64

func (i *looseInteger) UnmarshalJSON(data []byte) error {
	parsed, _ := strconv.ParseInt(strings.Trim(string(data), `"`), 10, 64)
	*i = looseInteger(parsed)
	return nil
}

func (g *newChatGuard) handleCapNotification(info *newChatCapInfo) {
	if g == nil {
		return
	}
	g.setCap(info, nil)
	g.emit()
}

func (g *newChatGuard) setCap(info *newChatCapInfo, ifID *uint64) {
	status := types.NewChatCapStatus(info.Status)
	switch status {
	case types.NewChatCapFirstWarning, types.NewChatCapSecondWarning, types.NewChatCapCapped:
	default:
		status = types.NewChatCapNone
	}
	g.lock.Lock()
	defer g.lock.Unlock()
	if ifID != nil {
		if *ifID != g.capID {
			return
		}
	} else if g.state.Cap.Known && info.ServerSent > 0 && int64(info.ServerSent) <= g.capSentAt {
		return // out of order notification
	}
	g.state.Cap = types.NewChatCap{
		Known:      true,
		Status:     status,
		Used:       min(int64(info.Used), int64(info.Total)),
		Total:      int64(info.Total),
		CycleStart: time.Unix(int64(info.CycleStart), 0),
		CycleEnd:   time.Unix(int64(info.CycleEnd), 0),
	}
	g.capSentAt = int64(info.ServerSent)
	g.capID++
}

// emit dispatches the current state if it's different from the last dispatched one.
func (g *newChatGuard) emit() {
	g.emitLock.Lock()
	defer g.emitLock.Unlock()
	state := g.current()
	if state == g.emitted {
		return
	}
	g.emitted = state
	g.cli.dispatchEvent(&events.NewChatRestrictionUpdate{NewChatRestriction: state})
}
