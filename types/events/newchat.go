// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

package events

import "go.mau.fi/whatsmeow/types"

// NewChatRestrictionUpdate is emitted when the known state of the new chat restrictions changes.
// It's only emitted after calling Client.EnableNewChatGuard.
//
// A lock ending because its deadline passed doesn't emit anything: use the deadlines in the state.
type NewChatRestrictionUpdate struct {
	types.NewChatRestriction
}
