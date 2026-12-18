package whatsmeow

import (
	"errors"

	"go.mau.fi/libsignal/signalerror"

	"go.mau.fi/whatsmeow/wam"
)

// wamFailure maps the errors we can tell apart to E2E_FAILURE_REASON; anything else is left out of the event.
func wamFailure(err error) *int {
	var v int
	switch {
	case errors.Is(err, signalerror.ErrUntrustedIdentity):
		v = wam.FailureUntrustedIdentity
	case errors.Is(err, ErrNoSession):
		v = wam.FailureNoSession
	default:
		return nil
	}
	return &v
}
