// Package testhook holds the key to workos.TestHooks. Being internal to the
// module, it keeps that function callable by workostest alone.
package testhook

// Key is the argument workos.TestHooks asks for.
type Key struct{ _ struct{} }
