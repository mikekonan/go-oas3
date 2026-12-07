package generator

import (
	"fmt"
	"strings"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"

	"github.com/mikekonan/go-oas3/v2/internal/configurator"
)

// TestBounds: an integer bound that is not whole rounds inward, one beyond
// int64 gives the same rule on every CPU, and an int32 keeps to its range.
func TestBounds(t *testing.T) {
	big := 9223372036854776000.0
	for _, tc := range []struct {
		name   string
		compat bool
		schema openapi3.Schema
		want   string
	}{
		{name: "half", schema: openapi3.Schema{Min: new(2.5), Max: new(7.5)}, want: "v4.Min(3), v4.Max(7)"},
		{name: "negative", schema: openapi3.Schema{Min: new(-7.5), Max: new(-2.5)}, want: "v4.Min(-7), v4.Max(-3)"},
		{name: "exclusive half", schema: openapi3.Schema{Min: new(2.5), ExclusiveMin: openapi3.ExclusiveBound{Bool: new(true)}}, want: "v4.Min(3)"},
		{name: "exclusive whole", schema: openapi3.Schema{Min: new(2.0), ExclusiveMin: openapi3.ExclusiveBound{Bool: new(true)}}, want: "v4.Min(2).Exclusive()"},
		{name: "max beyond int64", schema: openapi3.Schema{Min: new(0.0), Max: &big}, want: "v4.Min(0)"},
		{name: "min beyond int64", schema: openapi3.Schema{Min: &big}, want: "v4.Min(math.MaxInt64).Exclusive()"},
		{name: "number", schema: openapi3.Schema{Type: &openapi3.Types{"number"}, Min: new(2.5)}, want: "v4.Min(2.5)"},
		{name: "int32", schema: openapi3.Schema{Format: "int32", Max: new(10.0)}, want: "v4.Min(-2147483648), v4.Max(10)"},
		{name: "int32 wide", schema: openapi3.Schema{Format: "int32", Min: new(-1e10), Max: new(1e10)}, want: "v4.Min(-2147483648), v4.Max(2147483647)"},
		{name: "compat int32", compat: true, schema: openapi3.Schema{Format: "int32"}, want: ""},
		{name: "compat half", compat: true, schema: openapi3.Schema{Min: new(2.5), Max: new(-2.5)}, want: "v4.Min(2), v4.Max(-2)"},
		{name: "compat beyond int64", compat: true, schema: openapi3.Schema{Max: &big}, want: ""},
	} {
		cfg := &configurator.Config{Package: "p", ComponentsPackage: "p", Compat: tc.compat}
		n := NewNormalizer(false)
		g := New(n, NewType(n, cfg), cfg)
		if tc.schema.Type == nil {
			tc.schema.Type = &openapi3.Types{"integer"}
		}

		var got []string
		for _, rule := range g.bounds(&tc.schema) {
			got = append(got, fmt.Sprintf("%#v", rule))
		}

		if strings.Join(got, ", ") != tc.want {
			t.Errorf("%s: %s, want %s", tc.name, got, tc.want)
		}
	}
}
