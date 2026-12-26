// Package httpx holds the three helpers every handler uses (JSON, Error,
// Decode) and the envelope writer the middleware chain shares with them, so
// a client sees one error shape whether a handler or the framework produced
// it.
package httpx

import (
	"bytes"
	"context"
	"encoding/json"
	stderrors "errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"

	"github.com/guilhermebr/gox/pkg/errors"
	"github.com/guilhermebr/gox/pkg/log"
)

// JSON writes v as JSON with the given status.
func JSON(w http.ResponseWriter, status int, v any) error {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	return json.NewEncoder(w).Encode(v)
}

// Envelope is re-exported so middleware built on httpx need not import
// pkg/errors for the type alone.
type Envelope = errors.Envelope

// ErrorRenderer renders an error for requests that want something other
// than the JSON envelope (an HTML page). It returns false to decline, in
// which case the envelope is written.
type ErrorRenderer func(w http.ResponseWriter, r *http.Request, status int, env errors.Envelope) bool

type rendererKey struct{}

// WithErrorRenderer stores a renderer in ctx. gox/web installs one so
// framework rejections become error pages for browser requests.
func WithErrorRenderer(ctx context.Context, fn ErrorRenderer) context.Context {
	return context.WithValue(ctx, rendererKey{}, fn)
}

// WriteError renders an error response: the context's ErrorRenderer if one
// accepts the request, otherwise the JSON envelope. Middleware and the
// server wrapper use it for every rejection they produce.
func WriteError(w http.ResponseWriter, r *http.Request, status int, env errors.Envelope) {
	if fn, ok := r.Context().Value(rendererKey{}).(ErrorRenderer); ok && fn != nil {
		if fn(w, r, status, env) {
			return
		}
	}
	WriteEnvelope(w, status, env)
}

// WriteEnvelope writes an error envelope with the given status.
func WriteEnvelope(w http.ResponseWriter, status int, env errors.Envelope) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(env)
}

// Error renders err as the standard envelope. It applies the error mappers
// stored in the request context (the app installs its WithErrorMapper
// functions there), stamps the request id, and logs server-side failures
// with their cause. Client errors are not logged: they are the API working
// as designed.
//
// The error field of that log line leaves out the public message, which a
// service may localize: it holds the cause, or the name of the code when
// there is none. The full text, message included, is in error_message.
func Error(w http.ResponseWriter, r *http.Request, err error) {
	ctx := r.Context()
	err = errors.Map(err, Mappers(ctx)...)
	status, env := errors.ToEnvelope(err, log.RequestID(ctx))
	if status >= http.StatusInternalServerError {
		attrs := []slog.Attr{
			slog.String(log.KeyError, logText(err)),
			slog.Int("status", status),
			slog.String("code", env.Code),
		}
		if _, ok := stderrors.AsType[*errors.Error](err); ok {
			attrs = append(attrs, slog.String("error_message", err.Error()))
		}
		log.FromContext(ctx).LogAttrs(ctx, slog.LevelError, "request failed", attrs...)
	}
	WriteError(w, r, status, env)
}

// Decode reads a JSON body into v strictly: unknown fields, anything but
// whitespace after the value, empty bodies and bodies over the MaxBytes limit
// are all invalid-argument errors with a message that says what was wrong. A
// body over the limit is a 413 whatever else is wrong with it; the rest are
// 400.
func Decode(r *http.Request, v any) error {
	// The whole body is read before any of it is parsed, so that which error
	// wins does not depend on how much the JSON decoder happens to buffer.
	body, err := io.ReadAll(r.Body)
	if err != nil {
		if maxErr, ok := stderrors.AsType[*http.MaxBytesError](err); ok {
			return errors.Newf(errors.CodeInvalidArgument, "request body too large (limit %d bytes)", maxErr.Limit).
				WithHTTPStatus(http.StatusRequestEntityTooLarge)
		}
		return errors.Wrap(err, errors.CodeInvalidArgument, fmt.Sprintf("invalid JSON body: %v", err))
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		if stderrors.Is(err, io.EOF) {
			return errors.New(errors.CodeInvalidArgument, "request body is empty")
		}
		return errors.Wrap(err, errors.CodeInvalidArgument, fmt.Sprintf("invalid JSON body: %v", err))
	}
	// Not dec.More: it answers false for a closing bracket or brace too.
	if err := dec.Decode(new(json.RawMessage)); !stderrors.Is(err, io.EOF) {
		return errors.New(errors.CodeInvalidArgument, "request body has trailing data after the JSON value")
	}
	return nil
}

type mappersKey struct{}

// WithMappers stores error mappers in ctx for Error to apply.
func WithMappers(ctx context.Context, mappers ...errors.Mapper) context.Context {
	if len(mappers) == 0 {
		return ctx
	}
	return context.WithValue(ctx, mappersKey{}, mappers)
}

// Mappers returns the mappers stored by WithMappers, or nil.
func Mappers(ctx context.Context) []errors.Mapper {
	m, _ := ctx.Value(mappersKey{}).([]errors.Mapper)
	return m
}
