// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

package types

import "time"

// NewChatLockReason says which account restriction prevents starting new chats.
type NewChatLockReason string

const (
	// NewChatLockTimelock is the temporary "reachout timelock".
	NewChatLockTimelock NewChatLockReason = "timelock"
	// NewChatLockCapped is the exhausted quota of new chats in the current cycle.
	NewChatLockCapped NewChatLockReason = "capped"
)

// NewChatCapStatus is the usage level of the new chat quota.
type NewChatCapStatus string

const (
	NewChatCapNone          NewChatCapStatus = "NONE"
	NewChatCapFirstWarning  NewChatCapStatus = "FIRST_WARNING"
	NewChatCapSecondWarning NewChatCapStatus = "SECOND_WARNING"
	NewChatCapCapped        NewChatCapStatus = "CAPPED"
)

// NewChatTimelock is the temporary restriction on messaging people who haven't messaged the account.
type NewChatTimelock struct {
	Known  bool // False until the server has told the state.
	Active bool
	Until  time.Time
	// UntilAssumed is true if the server didn't send an end time and Until is only a short default.
	UntilAssumed    bool
	EnforcementType string
}

// NewChatCap is the quota of new chats per cycle.
type NewChatCap struct {
	Known      bool // False until the server has told the state.
	Status     NewChatCapStatus
	Used       int64
	Total      int64
	CycleStart time.Time
	CycleEnd   time.Time
}

// NewChatRestriction is the last known state of the new chat restrictions of the account.
type NewChatRestriction struct {
	Timelock NewChatTimelock
	Cap      NewChatCap
}

// LockedAt returns the restriction in force at the given time, or an empty reason if there isn't one.
// Warnings, expired deadlines and unknown states never lock.
func (r NewChatRestriction) LockedAt(now time.Time) (reason NewChatLockReason, until time.Time) {
	if r.Timelock.Known && r.Timelock.Active && now.Before(r.Timelock.Until) {
		return NewChatLockTimelock, r.Timelock.Until
	}
	if r.Cap.Known && r.Cap.Status == NewChatCapCapped && !now.After(r.Cap.CycleEnd) {
		return NewChatLockCapped, r.Cap.CycleEnd
	}
	return "", time.Time{}
}
