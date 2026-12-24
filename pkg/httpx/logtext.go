package httpx

import (
	"strings"

	"github.com/guilhermebr/gox/pkg/errors"
)

// logText renders err for the error field of a log line: err.Error() without
// the public message of any *errors.Error in it, because a service may
// localize that message and the field must stay the same for every client. A
// coded error reads as its cause, or as the name of its code when it has
// none; text added around it with %w stays.
func logText(err error) string {
	//nolint:errorlint // this walks the chain one error at a time
	switch e := err.(type) {
	case *errors.Error:
		if cause := e.Unwrap(); cause != nil {
			return logText(cause)
		}
		return e.Code().String()
	case interface{ Unwrap() error }:
		text, inner := err.Error(), e.Unwrap()
		if inner == nil {
			return text
		}
		// The wrapped text usually ends the message, and the context before
		// it may contain the same words.
		old := inner.Error()
		if i := strings.LastIndex(text, old); i >= 0 {
			return text[:i] + logText(inner) + text[i+len(old):]
		}
		return text
	case interface{ Unwrap() []error }:
		var b strings.Builder
		rest := err.Error()
		for _, inner := range e.Unwrap() {
			if inner == nil {
				continue
			}
			before, after, ok := strings.Cut(rest, inner.Error())
			if !ok {
				continue
			}
			b.WriteString(before + logText(inner))
			rest = after
		}
		return b.String() + rest
	}
	return err.Error()
}
