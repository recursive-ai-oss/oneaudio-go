// Package core holds what the root package and the codec packages share:
// errors, limits, formats, and the seam through which a codec plugs into the
// root package. The root re-exports the public parts, so codec packages never
// import it.
package core

import (
	"errors"
	"fmt"
	"strconv"
)

// The error kinds, besides errors.ErrUnsupported.
var (
	ErrFormat = errors.New("invalid data")
	ErrLimit  = errors.New("limit exceeded")
)

// Error is documented on the root package's alias.
type Error struct {
	Codec  Codec
	Offset int64
	Reason string
	Err    error
}

// Errorf returns an *Error. kind is ErrFormat, ErrLimit or
// errors.ErrUnsupported; offset is -1 when there is no byte position to report.
func Errorf(kind error, c Codec, offset int64, format string, args ...any) *Error {
	return &Error{Codec: c, Offset: offset, Reason: fmt.Sprintf(format, args...), Err: kind}
}

func (e *Error) Error() string {
	s := "oneaudio: "
	if e.Codec != 0 {
		s += e.Codec.String() + ": "
	}
	if e.Err != nil {
		s += e.Err.Error()
	}
	if e.Offset >= 0 {
		s += " at byte " + strconv.FormatInt(e.Offset, 10)
	}
	if e.Reason != "" {
		s += ": " + e.Reason
	}
	return s
}

// Unwrap returns the error kind.
func (e *Error) Unwrap() error { return e.Err }
