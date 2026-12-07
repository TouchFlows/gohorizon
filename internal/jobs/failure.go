package jobs

import (
	"context"
	"database/sql/driver"
	"errors"
	"net"
)

// The categories a dead-lettered entry is filed under. A person deciding whether to requeue reads the
// category first: a timeout and a dependency that is down are retried once the cause is gone, while a
// handler failure needs the job looked at. Entries written before categories existed are "unrecorded".
const (
	FailureTimeout     = "timeout"
	FailureUnavailable = "unavailable"
	FailureHandler     = "handler"
)

// FailureCategory names the kind of failure a handler's error is. The attempt's own deadline is a
// timeout; a connection the handler could not open or keep is an unavailable dependency; any other error
// is the handler's own. The reason is kept in the stream for the operator who reads it there, and the
// category is what the listing shows.
func FailureCategory(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return FailureTimeout
	case errors.Is(err, driver.ErrBadConn), isNetworkError(err):
		return FailureUnavailable
	default:
		return FailureHandler
	}
}

func isNetworkError(err error) bool {
	var netErr net.Error
	return errors.As(err, &netErr)
}
