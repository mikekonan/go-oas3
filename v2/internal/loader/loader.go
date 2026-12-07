package loader

import (
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/getkin/kin-openapi/openapi3"

	"github.com/mikekonan/go-oas3/v2/internal/configurator"
)

type Loader struct {
	config *configurator.Config
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func New(config *configurator.Config) *Loader {
	return &Loader{config: config}
}

func (fn roundTripperFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return fn(req)
}

// Load reads the spec and the documents its $refs name. The -authorization
// headers go only to the scheme and host of the spec, not to the host of
// another document or of a redirect. A spec read over HTTP cannot read
// local files: its author does not own the disk of the machine that runs
// the generator.
func (loader *Loader) Load() (*openapi3.T, error) {
	var headers http.Header
	if loader.config.Authorization != "" {
		var err error
		if headers, err = loader.config.Headers(); err != nil {
			return nil, err
		}
	}

	u, err := url.Parse(loader.config.SwaggerAddr)
	if err != nil {
		return nil, err
	}

	remote := u.Scheme != "" && u.Host != ""
	openapiLoader := openapi3.NewLoader()
	openapiLoader.IsExternalRefsAllowed = true
	openapiLoader.ReadFromURIFunc = openapi3.URIMapCache(openapi3.ReadFromURIs(
		openapi3.ReadFromHTTP(client(u, headers)),
		func(l *openapi3.Loader, location *url.URL) ([]byte, error) {
			if remote && location.Host == "" {
				return nil, fmt.Errorf("%s: a spec read over HTTP cannot read local files", location)
			}

			return openapi3.ReadFromFile(l, location)
		},
	))

	var doc *openapi3.T
	if remote {
		doc, err = openapiLoader.LoadFromURI(u)
	} else {
		doc, err = openapiLoader.LoadFromFile(loader.config.SwaggerAddr)
	}

	if err != nil {
		return nil, err
	}

	if err := check(doc); err != nil {
		return nil, err
	}

	return doc, nil
}

// client adds headers to the requests that go to the scheme and host of
// spec.
func client(spec *url.URL, headers http.Header) *http.Client {
	return &http.Client{
		Timeout: time.Minute,
		Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
			if req.URL.Scheme == spec.Scheme && req.URL.Host == spec.Host {
				req = req.Clone(req.Context())
				for key, value := range headers {
					req.Header[key] = value
				}
			}

			return http.DefaultTransport.RoundTrip(req)
		}),
	}
}
