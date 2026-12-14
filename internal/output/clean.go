package output

import (
	"reflect"
	"strings"
	"unicode"
)

// Clean makes text written by others safe to print: a title, a branch or a file
// name must not move the cursor, nor reorder what is on the line.
func Clean(s string) string {
	s = strings.Map(func(r rune) rune {
		if r == '\t' || r == '\n' {
			return ' '
		}
		return visible(r)
	}, s)
	return strings.TrimSpace(s)
}

// CleanText does the same for a text of several lines, which stay as they are.
func CleanText(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\t' || r == '\n' {
			return r
		}
		return visible(r)
	}, s)
}

// visible drops the control characters and the invisible ones: the first drive a
// terminal, the second hide text from a person and not from a model.
func visible(r rune) rune {
	if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == unicode.ReplacementChar {
		return -1
	}
	return r
}

// CleanAll applies CleanText to every string that v points to, in structs, lists
// and maps. Content from outside goes through it when it is loaded, so that no
// command has to remember to do it.
func CleanAll(v any) { cleanValue(reflect.ValueOf(v)) }

func cleanValue(v reflect.Value) {
	switch v.Kind() {
	case reflect.Pointer:
		if !v.IsNil() {
			cleanValue(v.Elem())
		}
	case reflect.Interface:
		if v.IsNil() || !v.CanSet() {
			return
		}
		inner := reflect.New(v.Elem().Type()).Elem()
		inner.Set(v.Elem())
		cleanValue(inner)
		v.Set(inner)
	case reflect.String:
		if v.CanSet() {
			v.SetString(CleanText(v.String()))
		}
	case reflect.Slice, reflect.Array:
		for i := range v.Len() {
			cleanValue(v.Index(i))
		}
	case reflect.Struct:
		for i := range v.NumField() {
			if v.Type().Field(i).IsExported() {
				cleanValue(v.Field(i))
			}
		}
	case reflect.Map:
		for _, k := range v.MapKeys() {
			item := reflect.New(v.Type().Elem()).Elem()
			item.Set(v.MapIndex(k))
			cleanValue(item)
			key := reflect.New(k.Type()).Elem()
			key.Set(k)
			cleanValue(key)
			v.SetMapIndex(k, reflect.Value{})
			v.SetMapIndex(key, item)
		}
	}
}
