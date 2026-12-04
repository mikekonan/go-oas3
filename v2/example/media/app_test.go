package media

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/mikekonan/go-oas3/v2/oas"
)

type (
	parcels  struct{}
	failures struct{}
)

func (failures) Respond(_ context.Context, _ oas.Operation, fs []oas.Failure) oas.Failure {
	return fs[0]
}

func (parcels) PostCodes(context.Context, PostCodesRequest) PostCodesResponse {
	return PostCodes204
}

func (parcels) PostGrades(context.Context, PostGradesRequest) PostGradesResponse {
	return PostGrades204
}

func (parcels) PutLabels(_ context.Context, req PutLabelsRequest) PutLabelsResponse {
	return PutLabels200.Body(append(req.Body, '!'))
}

func (parcels) PostManifests(_ context.Context, req PostManifestsRequest) PostManifestsResponse {
	return PostManifests200.Body(req.Body)
}

func (parcels) PostLines(_ context.Context, req PostLinesRequest) PostLinesResponse {
	return PostLines200.Body(PostLines200TextXML{Qty: req.Body.Qty, Unit: PostLines200TextXMLUnitEnum(req.Body.Unit)})
}

func (parcels) PostNotes(_ context.Context, req PostNotesRequest) PostNotesResponse {
	return PostNotes200.Body(strings.ToUpper(req.Body))
}

func (parcels) PostProblems(context.Context, PostProblemsRequest) PostProblemsResponse {
	return PostProblems204
}

func (parcels) PostFeeds(_ context.Context, req PostFeedsRequest) PostFeedsResponse {
	return PostFeeds200.Body(req.Body)
}

func (parcels) GetReports(context.Context, GetReportsRequest) GetReportsResponse {
	return GetReports200.Body("a,b\n1,2\n")
}

func (parcels) GetRoutes(context.Context, GetRoutesRequest) GetRoutesResponse {
	return GetRoutes200.Body(Manifest{Ref: "r1"})
}

func (parcels) PostRoutes(context.Context, PostRoutesRequest) PostRoutesResponse {
	return PostRoutes204
}

func (parcels) PutRoutes(context.Context, PutRoutesRequest) PutRoutesResponse {
	return PutRoutes204
}

func (parcels) PostScans(_ context.Context, req PostScansRequest) PostScansResponse {
	return PostScans200.Body(req.Body)
}

// TestMedia covers the bodies that are not JSON: text and bytes go in and
// out as they are, XML and +json by their kind, and a range such as */*
// goes out as the type of the body. A range read as JSON takes JSON types
// only, since a browser sends a form, text/plain or no type to any site
// without asking it first; a range read as it is takes any. encoding/xml writes the elements in the
// order of the property names and keeps the wrapper of an empty list.
func TestMedia(t *testing.T) {
	router := chi.NewRouter()
	if err := Mount(router, Services{Parcels: parcels{}}, failures{}); err != nil {
		t.Fatalf("mount: %v", err)
	}

	srv := httptest.NewServer(router)
	t.Cleanup(srv.Close)

	cases := []struct {
		name, method, path, ct, body string
		status                       int
		wantCT, want                 string
	}{
		{"text", "POST", "/notes", "text/plain", "hello", 200, "text/plain", "HELLO"},
		{"text too long", "POST", "/notes", "text/plain; charset=utf-8", "hello!", 400, "", ""},
		{"text empty", "POST", "/notes", "text/plain", "", 200, "text/plain", ""},
		{"bytes", "PUT", "/labels", "application/octet-stream", "\x89PNG", 200, "image/png", "\x89PNG!"},
		{"bytes missing", "PUT", "/labels", "", "", 200, "image/png", "!"},
		{"xml", "POST", "/manifests", "text/xml", "<manifest><Ref>r1</Ref></manifest>", 200, "text/xml", "<manifest><Ref>r1</Ref></manifest>"},
		{"xml names", "POST", "/manifests", "text/xml",
			`<manifest id="7"><stops><stop>a</stop><stop>b</stop></stops><line><qty>2</qty></line><line><qty>3</qty></line><Ref>r1</Ref></manifest>`,
			200, "text/xml", `<manifest id="7"><Ref>r1</Ref><line><qty>2</qty></line><line><qty>3</qty></line><stops><stop>a</stop><stop>b</stop></stops></manifest>`},
		{"xml without writeOnly", "POST", "/manifests", "text/xml",
			`<manifest><Ref>r1</Ref><token>t</token><line note="n"><qty>2</qty></line></manifest>`,
			200, "text/xml", `<manifest><Ref>r1</Ref><line><qty>2</qty></line></manifest>`},
		{"xml too long", "POST", "/manifests", "text/xml", "<manifest><Ref>r12345</Ref></manifest>", 400, "", ""},
		{"xml without a required element", "POST", "/manifests", "text/xml", "<manifest></manifest>", 400, "", ""},
		{"xml without a required nested element", "POST", "/manifests", "text/xml", "<manifest><Ref>r1</Ref><line></line></manifest>", 400, "", ""},
		{"xml nested too small", "POST", "/manifests", "text/xml", "<manifest><Ref>r1</Ref><line><qty>0</qty></line></manifest>", 400, "", ""},
		{"xml enums", "POST", "/manifests", "text/xml", `<manifest mode="sea"><Ref>r1</Ref><line><qty>2</qty><unit>bag</unit></line></manifest>`,
			200, "text/xml", `<manifest mode="sea"><Ref>r1</Ref><line><qty>2</qty><unit>bag</unit></line></manifest>`},
		{"xml attribute off enum", "POST", "/manifests", "text/xml", `<manifest mode="rail"><Ref>r1</Ref></manifest>`, 400, "", ""},
		{"xml element off enum", "POST", "/manifests", "text/xml", "<manifest><Ref>r1</Ref><line><qty>2</qty><unit>crate</unit></line></manifest>", 400, "", ""},
		{"xml element twice", "POST", "/manifests", "text/xml", "<manifest><Ref>r1</Ref><Ref>r2</Ref></manifest>", 400, "", ""},
		{"xml nested element twice", "POST", "/manifests", "text/xml", "<manifest><Ref>r1</Ref><line><qty>9</qty><qty>2</qty></line></manifest>", 400, "", ""},
		{"xml object twice", "POST", "/manifests", "text/xml",
			"<manifest><Ref>r1</Ref><carrier><name>c1</name></carrier><carrier><name>c2</name></carrier></manifest>", 400, "", ""},
		// maxLength 4 counts the base64 text, so the value holds at most 3 bytes:
		// the 4 bytes of the text itself would fail.
		{"xml base64", "POST", "/manifests", "text/xml", `<manifest sig="aGk="><Ref>r1</Ref><stamp>aGk=</stamp></manifest>`,
			200, "text/xml", `<manifest sig="aGk="><Ref>r1</Ref><stamp>aGk=</stamp></manifest>`},
		{"xml base64 split into lines", "POST", "/manifests", "text/xml", "<manifest><Ref>r1</Ref><stamp>\n  aG\n  k=\n</stamp></manifest>",
			200, "text/xml", "<manifest><Ref>r1</Ref><stamp>aGk=</stamp></manifest>"},
		{"xml element not base64", "POST", "/manifests", "text/xml", "<manifest><Ref>r1</Ref><stamp>%%</stamp></manifest>", 400, "", ""},
		{"xml attribute not base64", "POST", "/manifests", "text/xml", `<manifest sig="%%"><Ref>r1</Ref></manifest>`, 400, "", ""},
		{"xml attribute twice", "POST", "/manifests", "text/xml", `<manifest mode="sea" mode="air"><Ref>r1</Ref></manifest>`, 400, "", ""},
		{"text enum", "POST", "/grades", "text/plain", "high", 204, "", ""},
		{"text off enum", "POST", "/grades", "text/plain", "mid", 400, "", ""},
		{"xml item named in an allOf", "POST", "/manifests", "text/xml", "<manifest><Ref>r1</Ref><seal>s1</seal><seal>s2</seal></manifest>",
			200, "text/xml", "<manifest><Ref>r1</Ref><seal>s1</seal><seal>s2</seal></manifest>"},
		{"xml item of an allOf too long", "POST", "/manifests", "text/xml", "<manifest><Ref>r1</Ref><seal>s123456789</seal></manifest>", 400, "", ""},
		{"xml with an optional object", "POST", "/manifests", "text/xml", "<manifest><Ref>r1</Ref><carrier><name>c1</name></carrier></manifest>",
			200, "text/xml", "<manifest><Ref>r1</Ref><carrier><name>c1</name></carrier></manifest>"},
		{"xml of another root", "POST", "/manifests", "text/xml", "<Manifest><Ref>r1</Ref></Manifest>", 400, "", ""},
		{"xml merged root", "POST", "/lines", "text/xml", "<line><qty>2</qty><unit>box</unit></line>", 200, "text/xml", "<line><qty>2</qty><unit>box</unit></line>"},
		{"xml merged without a required element", "POST", "/lines", "text/xml", "<line><qty>2</qty></line>", 400, "", ""},
		{"xml string as it is", "POST", "/feeds", "application/atom+xml", "<feed/>", 200, "application/atom+xml", "<feed/>"},
		{"problem json", "POST", "/problems", "application/problem+json", `{"Ref":"r1"}`, 204, "", ""},
		{"problem json too long", "POST", "/problems", "application/problem+json", `{"Ref":"r12345"}`, 400, "", ""},
		{"list item too long", "POST", "/codes", "application/json", `["ab","abcd"]`, 400, "", ""},
		{"list", "POST", "/codes", "application/json", `["ab","abc"]`, 204, "", ""},
		{"csv", "GET", "/reports", "", "", 200, "text/csv", "a,b\n1,2\n"},
		{"no schema", "POST", "/scans", "application/octet-stream", "raw", 200, "application/octet-stream", "raw"},
		{"range", "GET", "/routes", "", "", 200, "application/json", `{"Ref":"r1"}`},
		{"range body json", "POST", "/routes", "application/json", `{"Ref":"r1"}`, 204, "", ""},
		{"key in another case", "POST", "/routes", "application/json", `{"REF":"r1"}`, 400, "", ""},
		{"key in another case beside the key", "POST", "/routes", "application/json", `{"Ref":"r1","ref":"r2"}`, 400, "", ""},
		{"range body form", "POST", "/routes", "application/x-www-form-urlencoded", `{"Ref":"r1"}`, 400, "", ""},
		{"range body text", "POST", "/routes", "text/plain", `{"Ref":"r1"}`, 400, "", ""},
		{"range body without type", "POST", "/routes", "", `{"Ref":"r1"}`, 400, "", ""},
		{"range body as it is", "PUT", "/routes", "text/plain", "raw", 204, "", ""},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			req, err := http.NewRequestWithContext(t.Context(), c.method, srv.URL+c.path, strings.NewReader(c.body))
			if err != nil {
				t.Fatal(err)
			}

			if c.ct != "" {
				req.Header.Set("Content-Type", c.ct)
			}

			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}

			defer resp.Body.Close()
			got, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatal(err)
			}

			if resp.StatusCode != c.status || resp.Header.Get("Content-Type") != c.wantCT || string(got) != c.want {
				t.Errorf("got %d %q %q, want %d %q %q", resp.StatusCode, resp.Header.Get("Content-Type"), got, c.status, c.wantCT, c.want)
			}
		})
	}
}
