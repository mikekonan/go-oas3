package params

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
)

func newServer(t *testing.T) *httptest.Server {
	t.Helper()
	router := chi.NewRouter()
	if err := Mount(router, Services{Books: booksService{}}); err != nil {
		t.Fatalf("mount: %v", err)
	}

	srv := httptest.NewServer(router)
	t.Cleanup(srv.Close)

	return srv
}

func do(t *testing.T, req *http.Request) (int, string) {
	t.Helper()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do: %v", err)
	}

	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read: %v", err)
	}

	return resp.StatusCode, string(bytes.TrimSpace(raw))
}

// TestT10Params covers parameter parsing: lists in query and header, the
// check of every list item, boolean, number, date-time, x-go-pointer, an
// optional enum $ref and a minimum that excludes zero.
func TestT10Params(t *testing.T) {
	srv := newServer(t)
	base := "names=ab,cd&page=1"

	cases := []struct {
		name  string
		query string
		tags  []string
		want  int
		body  string
	}{
		{"defaults", base, nil, 200,
			`{"flag":false,"ids":null,"kind":"","names":["ab","cd"],"note":null,"op":"get","page":1,"ratio":0,"since":"","tags":null}`},
		{"all set", base + "&ids=1&ids=2&flag=true&ratio=0.75&since=2026-01-02T03:04:05Z&note=hi&kind=audio",
			[]string{"a, b", "ignored"}, 200,
			`{"flag":true,"ids":[1,2],"kind":"audio","names":["ab","cd"],"note":"hi","op":"get","page":1,"ratio":0.75,"since":"2026-01-02T03:04:05Z","tags":["a","b"]}`},
		{"empty note is absent", base + "&note=", nil, 200, `"note":null`},
		{"names missing", "page=1", nil, 400, `names`},
		{"names item too short", "names=ab,c&page=1", nil, 400, `Names: (1: the length must be no less than 2.)`},
		{"ids item zero", base + "&ids=1&ids=0", nil, 400, `Ids: (1: cannot be blank.)`},
		{"ids item not a number", base + "&ids=x", nil, 400, `strconv.Atoi`},
		{"tags item off regex", base, []string{"a,B"}, 400, `x-tags: (1: must be in a valid format`},
		{"flag not a boolean", base + "&flag=yes", nil, 400, `strconv.ParseBool`},
		{"ratio below minimum", base + "&ratio=0.25", nil, 400, `Ratio: must be no less than 0.5`},
		{"kind off enum", base + "&kind=video", nil, 400, `invalid Kind enum value`},
		{"page zero", "names=ab&page=0", nil, 400, `Page: cannot be blank`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req, _ := http.NewRequest(http.MethodGet, srv.URL+"/books?"+tc.query, nil)
			for _, v := range tc.tags {
				req.Header.Add("X-Tags", v)
			}

			status, body := do(t, req)
			if status != tc.want || !strings.Contains(body, tc.body) {
				t.Fatalf("got %d %s, want %d with %s", status, body, tc.want, tc.body)
			}
		})
	}
}

// TestT10Body covers the request body: the content type picks the
// operation, the last one is the fallback, list items are checked and a
// required value that its minimum excludes fails at zero.
func TestT10Body(t *testing.T) {
	srv := newServer(t)

	cases := []struct {
		name string
		ct   string
		body string
		want string
	}{
		{"json", "application/json", `{"title":"Go","copies":2}`, `"op":"json","page":2,"ratio":0,"since":"","tags":null,"title":"Go"}`},
		{"json with charset", "application/json; charset=utf-8", `{"copies":1}`, `"op":"json"`},
		{"xml", "application/xml", `<Book><Copies>3</Copies></Book>`, `"op":"xml","page":3,`},
		{"no content type falls back to the last", "", `<Book><Copies>4</Copies></Book>`, `"op":"xml","page":4,`},
		{"copies zero", "application/json", `{"copies":0}`, `"op":"json error"`},
		{"page item zero", "application/json", `{"copies":1,"pages":[1,0]}`, `"op":"json error"`},
		{"nested item empty", "application/json", `{"copies":1,"shelves":[["a"],[""]]}`, `"op":"json error"`},
		{"title short", "application/json", `{"copies":1,"title":"G"}`, `"op":"json error"`},
		{"title omitted", "application/json", `{"copies":1}`, `"op":"json","page":1,"ratio":0,"since":"","tags":null}`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req, _ := http.NewRequest(http.MethodPost, srv.URL+"/books", strings.NewReader(tc.body))
			if tc.ct != "" {
				req.Header.Set("Content-Type", tc.ct)
			}

			status, body := do(t, req)
			if status != 200 || !strings.Contains(body, tc.want) {
				t.Fatalf("got %d %s, want 200 with %s", status, body, tc.want)
			}
		})
	}
}
