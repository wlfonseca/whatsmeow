// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

package whatsmeow

import (
	"context"
	"errors"
	"fmt"
	"time"

	"go.mau.fi/whatsmeow/appstate"
	waBinary "go.mau.fi/whatsmeow/binary"
)

const appStateResyncCooldown = 6 * time.Hour

// AppStateCollectionError is returned when the server answers an app state collection with type="error".
// It's only returned if ResyncAppStateOnNotFound is set; otherwise the error is ignored like before.
type AppStateCollectionError struct {
	Name appstate.WAPatchName
	Code int
	Node *waBinary.Node
}

func (e *AppStateCollectionError) Error() string {
	return fmt.Sprintf("server returned error for app state %s: %s", e.Name, e.Node)
}

func isAppStateNotFound(err error) bool {
	var colErr *AppStateCollectionError
	return errors.As(err, &colErr) && colErr.Code == 404
}

func (cli *Client) appStateCollectionError(name appstate.WAPatchName, collection *waBinary.Node) error {
	if !cli.ResyncAppStateOnNotFound || collection.AttrGetter().OptionalString("type") != "error" {
		return nil
	}
	errorTag, _ := collection.GetOptionalChildByTag("error")
	return &AppStateCollectionError{Name: name, Code: errorTag.AttrGetter().OptionalInt("code"), Node: &errorTag}
}

func (cli *Client) sendAppStateIQ(ctx context.Context, query infoQuery) (*waBinary.Node, error) {
	if cli.appStateIQ != nil {
		return cli.appStateIQ(ctx, query)
	}
	return cli.sendIQ(ctx, query)
}

type appStateResync struct {
	at   time.Time
	done chan struct{}
}

// claimAppStateResync returns a release func if the caller may resync the collection now,
// otherwise the channel of the resync in progress (nil if none).
func (cli *Client) claimAppStateResync(name appstate.WAPatchName) (release func(), inProgress <-chan struct{}) {
	if !cli.ResyncAppStateOnNotFound {
		return nil, nil
	}
	cli.appStateResyncLock.Lock()
	defer cli.appStateResyncLock.Unlock()
	if prev := cli.appStateResyncs[name]; prev != nil && time.Since(prev.at) < appStateResyncCooldown {
		return nil, prev.done
	}
	cur := &appStateResync{at: time.Now(), done: make(chan struct{})}
	cli.appStateResyncs[name] = cur
	return func() { close(cur.done) }, nil
}

func (cli *Client) syncAppState(ctx context.Context, name appstate.WAPatchName, fullSync bool) error {
	eventsToDispatch, err := cli.fetchAppState(ctx, name, fullSync, false)
	if err != nil {
		return err
	}
	go func() {
		for _, evt := range eventsToDispatch {
			cli.dispatchEvent(evt)
		}
	}()
	return nil
}

// syncAppStateBeforeSend downloads a collection that has no local version before patching it,
// like WhatsApp Web, which doesn't upload mutations until the initial sync of the collection is done.
func (cli *Client) syncAppStateBeforeSend(ctx context.Context, name appstate.WAPatchName) error {
	if err := cli.syncAppState(ctx, name, false); err != nil {
		return fmt.Errorf("failed to sync app state %s before sending: %w", name, err)
	}
	return nil
}

// retryAppStateAfterNotFound downloads the snapshot of the collection and sends the patch once more.
// If the collection was resynced recently, it waits for that resync and only retries if the version moved.
func (cli *Client) retryAppStateAfterNotFound(ctx context.Context, patch appstate.PatchInfo, sentVersion uint64, mainErr error) error {
	release, inProgress := cli.claimAppStateResync(patch.Type)
	if release == nil {
		if inProgress != nil {
			select {
			case <-inProgress:
			case <-ctx.Done():
				return mainErr
			}
		}
		current, _, err := cli.Store.AppState.GetAppStateVersion(ctx, string(patch.Type))
		if err != nil || current == sentVersion || current == 0 {
			return mainErr
		}
		return cli.sendAppState(ctx, patch, false)
	}
	defer release()
	cli.Log.Warnf("App state %s v%d not found on server when sending, downloading snapshot", patch.Type, sentVersion)
	if err := cli.syncAppState(ctx, patch.Type, true); err != nil {
		return fmt.Errorf("%w (also, resyncing failed: %w)", mainErr, err)
	}
	return cli.sendAppState(ctx, patch, false)
}
