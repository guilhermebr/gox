package config

import (
	"net/url"
	"reflect"
	"slices"
	"strings"
)

const hidden = "xxxxxx"

// maskedCopy returns a pointer to a copy of the struct v points at, with
// the fields tagged `mask` already hidden. conf masks the user and password
// of a URL by looking for their re-encoded form, and prints the raw value
// when it differs from what was typed: a password with a "!" is enough.
func maskedCopy(v any) any {
	p := reflect.ValueOf(v)
	if p.Kind() != reflect.Pointer || p.IsNil() || p.Elem().Kind() != reflect.Struct {
		return v // conf reports the error
	}
	return copyStruct(p.Elem()).Interface()
}

func copyStruct(s reflect.Value) reflect.Value {
	c := reflect.New(s.Type())
	c.Elem().Set(s)
	for i := range s.NumField() {
		f := c.Elem().Field(i)
		if !f.CanSet() {
			continue
		}
		masked := slices.Contains(strings.Split(s.Type().Field(i).Tag.Get("conf"), ","), "mask")
		f.Set(copyField(f, masked))
	}
	return c
}

// copyField copies what the struct copy still shares with the original, so
// that hiding a value never changes the loaded configuration.
func copyField(f reflect.Value, masked bool) reflect.Value {
	switch {
	case f.Kind() == reflect.Pointer && !f.IsNil():
		c := reflect.New(f.Type().Elem())
		c.Elem().Set(copyField(f.Elem(), masked))
		return c.Convert(f.Type())
	case f.Kind() == reflect.Struct:
		return copyStruct(f).Elem()
	case masked && f.Kind() == reflect.String:
		return reflect.ValueOf(maskValue(f.String())).Convert(f.Type())
	case masked && f.Kind() == reflect.Map && !f.IsNil():
		c := reflect.MakeMapWithSize(f.Type(), f.Len())
		for it := f.MapRange(); it.Next(); {
			c.SetMapIndex(it.Key(), copyField(it.Value(), masked))
		}
		return c
	}
	return f
}

// maskValue hides a secret. Of a URL with user information it keeps the
// scheme, host and path, which tell one server from another. A second @
// means the password may reach into the host or the path, so nothing is kept.
func maskValue(raw string) string {
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.User == nil || u.Scheme == "" || u.Host == "" || strings.Count(raw, "@") != 1 {
		return hidden
	}
	s := u.Scheme + "://" + hidden + ":" + hidden + "@" + u.Host + u.EscapedPath()
	if u.RawQuery != "" {
		s += "?" + hidden
	}
	return s
}
