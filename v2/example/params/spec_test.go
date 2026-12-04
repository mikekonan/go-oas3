package params

import (
	"encoding/json"
	"maps"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/mikekonan/go-oas3/v2/oas"
)

// served is what a test reads from a served spec.
type served struct {
	Paths      map[string]map[string]json.RawMessage
	Components struct {
		Schemas         map[string]json.RawMessage
		SecuritySchemes map[string]json.RawMessage
	}
	Tags []struct {
		Name string
	}
}

func TestSpecFor(t *testing.T) {
	all := []string{"get /books", "get /books/{id}", "get /racks", "get /shelves/{shelf}", "post /books", "post /formats", "post /members/{member}", "put /shelves/{shelf}"}
	cases := []struct {
		audience oas.Audience
		show     func(ext string) bool
		ops      []string
		schemas  []string
		schemes  []string
		tags     []string
		has      []string
	}{
		{
			audience: oas.ComponentInternal,
			show:     func(ext string) bool { return ext == "x-rate-limit" || ext == "x-go-type" },
			ops:      all,
			schemas:  []string{"Book", "Copy", "Count", "Edition", "Half", "Kind", "Member", "Problem", "Rack", "Seen", "Series", "Shelved", "Title"},
			schemes:  []string{"Session", "Token"},
			tags:     []string{"books", "shelves", "members"},
			has:      []string{`"x-rate-limit"`, `"x-sign"`, `"x-trace":{"description":"a header`},
		},
		{
			// x-audience on the path item makes the members operation
			// component-internal.
			audience: oas.CompanyInternal,
			ops:      slices.DeleteFunc(slices.Clone(all), func(op string) bool { return op == "post /members/{member}" }),
			has:      []string{`"x-sign"`},
		},
		{
			audience: oas.ExternalPartner,
			ops:      []string{"get /books/{id}"},
			schemas:  []string{"Book", "Edition", "Half", "Problem", "Series", "Title"},
			tags:     []string{"books"},
		},
		{audience: oas.ExternalPublic, ops: []string{"get /books/{id}"}},
	}
	for _, c := range cases {
		t.Run(string(c.audience), func(t *testing.T) {
			rec := httptest.NewRecorder()
			SpecFor(c.audience, c.show)(rec, httptest.NewRequest("GET", "/spec", nil))
			body := rec.Body.String()
			if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
				t.Errorf("content type %q", ct)
			}

			var s served
			if err := json.Unmarshal(rec.Body.Bytes(), &s); err != nil {
				t.Fatalf("decode: %v", err)
			}

			var ops []string
			for path, item := range s.Paths {
				if len(item) == 0 {
					ops = append(ops, "nothing at "+path)
				}

				for method := range item {
					ops = append(ops, method+" "+path)
				}
			}

			slices.Sort(ops)
			if !slices.Equal(ops, c.ops) {
				t.Errorf("operations %v, want %v", ops, c.ops)
			}

			// Ours are never there, even when show lets them through; the
			// others only when show does.
			hidden := []string{`"x-go-`, `"x-log"`, `"x-trace":{"fields"`, `"x-audience"`, `"x-owner"`}
			if c.show == nil {
				hidden = append(hidden, `"x-rate-limit"`)
			}

			for _, ext := range hidden {
				if strings.Contains(body, ext) {
					t.Errorf("the spec has %s", ext)
				}
			}

			for _, want := range c.has {
				if !strings.Contains(body, want) {
					t.Errorf("the spec has no %s", want)
				}
			}

			if c.schemas == nil {
				return
			}

			if got := slices.Sorted(maps.Keys(s.Components.Schemas)); !slices.Equal(got, c.schemas) {
				t.Errorf("schemas %v, want %v", got, c.schemas)
			}

			if got := slices.Sorted(maps.Keys(s.Components.SecuritySchemes)); !slices.Equal(got, c.schemes) {
				t.Errorf("security schemes %v, want %v", got, c.schemes)
			}

			var tags []string
			for _, tag := range s.Tags {
				tags = append(tags, tag.Name)
			}

			if !slices.Equal(tags, c.tags) {
				t.Errorf("tags %v, want %v", tags, c.tags)
			}
		})
	}
}

func TestSpecForUnknown(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("no panic on an unknown audience")
		}
	}()

	SpecFor("everyone", nil)
}
