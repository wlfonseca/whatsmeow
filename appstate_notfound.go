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

func (cli *Client) claimAppStateResync(name appstate.WAPatchName) bool {
	if !cli.ResyncAppStateOnNotFound {
		return false
	}
	cli.appStateResyncLock.Lock()
	defer cli.appStateResyncLock.Unlock()
	if time.Since(cli.appStateResyncAt[name]) < appStateResyncCooldown {
		return false
	}
	cli.appStateResyncAt[name] = time.Now()
	return true
}

// retryAppStateAfterNotFound downloads the snapshot of the collection and sends the patch once more.
// If another call already resynced recently, it only retries when the local version moved since sentVersion.
func (cli *Client) retryAppStateAfterNotFound(ctx context.Context, patch appstate.PatchInfo, sentVersion uint64, mainErr error) error {
	if !cli.claimAppStateResync(patch.Type) {
		cli.appStateSyncLock.Lock()
		current, _, err := cli.Store.AppState.GetAppStateVersion(ctx, string(patch.Type))
		cli.appStateSyncLock.Unlock()
		if err != nil || current == sentVersion {
			return mainErr
		}
		return cli.sendAppState(ctx, patch, false)
	}
	cli.Log.Warnf("App state %s v%d not found on server when sending, downloading snapshot", patch.Type, sentVersion)
	eventsToDispatch, err := cli.fetchAppState(ctx, patch.Type, true, false)
	if err != nil {
		return fmt.Errorf("%w (also, resyncing failed: %w)", mainErr, err)
	}
	go func() {
		for _, evt := range eventsToDispatch {
			cli.dispatchEvent(evt)
		}
	}()
	return cli.sendAppState(ctx, patch, false)
}
