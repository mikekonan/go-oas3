package params

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/mikekonan/go-oas3/v2/oas"
)

var (
	errNoBook    = errors.New("no such book")
	errNoReader  = errors.New("unknown token")
	errNotYours  = errors.New("not your shelf")
	errReadOnly  = errors.New("read-only token")
	errNoSession = errors.New("unknown session")
	errNoMember  = errors.New("no such member")
)

// byErr is the classifier of the service: the one place that maps its
// errors to classes.
var byErr = oas.ClassifierFunc(func(err error) oas.Class {
	switch {
	case errors.Is(err, errNoBook), errors.Is(err, errNoMember):
		return oas.NotFound
	case errors.Is(err, errNotYours), errors.Is(err, errReadOnly):
		return oas.Forbidden
	default:
		return 0
	}
})

type (
	booksService   struct{}
	shelvesService struct{}
	// failures shows the cause inside the company and the status text
	// outside it; a bad token wins over a bad field.
	failures struct{}
	// membersService logs with the context of the request, so its lines
	// carry the fields that x-log marks.
	membersService struct {
		log *slog.Logger
	}
	// transforms are the transforms that x-log names.
	transforms struct{}
	// Reader is who a Token belongs to: the x-go-type of the scheme.
	Reader struct {
		Name    string
		Shelves []string
		Write   bool
	}
	// Isbn is the x-go-type of a book number. The generated Validate calls
	// its Validate, as it does the one of a generated type.
	Isbn string
	// Isbns is the x-go-type of a list of book numbers.
	Isbns []Isbn
	// tokens is the guard of Token. Every operation under Token has the
	// shelf parameter, so TokenInput reads it.
	tokens map[string]Reader
)

// Check lets a reader in to their own shelves; a write needs a token that
// may write.
func (i Isbn) Validate() error {
	if len(i) != 13 || strings.Trim(string(i), "0123456789") != "" {
		return errors.New("must be 13 digits")
	}

	return nil
}

func (t tokens) Check(_ context.Context, in TokenInput, cred oas.Credential) (Reader, error) {
	r, ok := t[cred.Value]
	switch {
	case !ok:
		return Reader{}, errNoReader
	case !slices.Contains(r.Shelves, in.GetShelf()):
		return Reader{}, errNotYours
	case slices.Contains(cred.Scopes, "shelves:write") && !r.Write:
		return Reader{}, errReadOnly
	}

	return r, nil
}

// Finish signs every response whose status declares x-sign, a failure
// too.
func (t tokens) Finish(_ context.Context, r Reader, out *oas.Outgoing) error {
	if !out.Declares("x-sign") {
		return nil
	}

	return out.Set("x-sign", sign(r.Name, out.Body))
}

// parseAisle reads the aisle of /racks. x-go-type-string-parse names it
// without a package, as a function of this package.
func parseAisle(raw string) (string, error) {
	return strings.ToUpper(raw), nil
}

func sign(name string, body []byte) string {
	sum := sha256.Sum256(append([]byte(name+":"), body...))

	return hex.EncodeToString(sum[:8])
}

// sessions is the guard of Session.
var sessions = oas.GuardFunc[SessionInput, string](func(_ context.Context, _ SessionInput, cred oas.Credential) (string, error) {
	if cred.Value != "s1" {
		return "", errNoSession
	}

	return "s1", nil
})

// GetShelvesShelf always has a reader: Token is in every branch.
func (shelvesService) GetShelvesShelf(_ context.Context, req GetShelvesShelfRequest) GetShelvesShelfResponse {
	// Finish of the Token guard fills x-sign.
	return GetShelvesShelf200.Headers(GetShelvesShelf200Headers{}).Body(Seen{Op: "get " + req.Security.Token.Name, Names: []string{req.Path.Shelf}})
}

// PutShelvesShelf has a reader or a session, whichever branch let it in.
func (shelvesService) PutShelvesShelf(_ context.Context, req PutShelvesShelfRequest) PutShelvesShelfResponse {
	who := "session"
	if req.Security.Token != nil {
		who = req.Security.Token.Name
	}

	return PutShelvesShelf200.Headers(PutShelvesShelf200Headers{}).Body(Seen{Op: "put " + who, Names: []string{req.Path.Shelf}, Page: req.Body.Copies})
}

// PostMembersMember logs one line and answers with the member it got.
func (s membersService) PostMembersMember(ctx context.Context, req PostMembersMemberRequest) PostMembersMemberResponse {
	if req.Path.Member == "gone" {
		return req.Fail(errNoMember)
	}

	s.log.InfoContext(ctx, "member seen")

	return PostMembersMember200.Body(Seen{Op: "post " + req.Path.Member})
}

// Keys shows which notes a member has, not what they say.
func (transforms) Keys(v map[string]string) slog.Value {
	return slog.StringValue(strings.Join(slices.Sorted(maps.Keys(v)), ","))
}

// Respond picks the failure the client gets and what it shows.
func (failures) Respond(_ context.Context, op oas.Operation, fs []oas.Failure) oas.Failure {
	f := fs[0]
	if i := slices.IndexFunc(fs, func(f oas.Failure) bool { return f.Class == oas.Unauthorized }); i >= 0 {
		f = fs[i]
	}

	if op.Audience.External() || f.Err == nil {
		f.Message, f.Field = http.StatusText(f.Status), ""
	} else {
		f.Message = f.Err.Error()
	}

	return f
}

// Problem builds every error body of the spec.
func (failures) Problem(_ context.Context, _ oas.Operation, f oas.Failure) Problem {
	return Problem{Error: f.Message}
}

// GetBooks returns the parsed parameters. A request that does not parse
// does not reach it: Mount answers with the default response.
func (booksService) GetBooks(_ context.Context, req GetBooksRequest) GetBooksResponse {
	q := req.Query

	return GetBooks200.Body(Seen{
		Op:    "get",
		Ids:   q.Ids,
		Names: q.Names,
		Tags:  req.Header.XTags,
		Flag:  q.Flag,
		Ratio: q.Ratio,
		Since: q.Since,
		Note:  q.Note,
		Kind:  string(q.Kind),
		Page:  q.Page,
	})
}

// PostFormats answers with the first format of the query, or paper, and
// sends back the query and the layout of the body in headers.
func (booksService) PostFormats(_ context.Context, req PostFormatsRequest) PostFormatsResponse {
	format := "paper"
	if len(req.Query.Formats) > 0 {
		format = string(req.Query.Formats[0])
	}

	headers := PostFormats200Headers{XFormat: PostFormats200HeadersXFormat(format), XCount: len(req.Query.Formats)}
	for _, f := range req.Query.Formats {
		headers.XFormats = append(headers.XFormats, Kind(f))
	}

	if req.Body.Layout != "" {
		headers.XLayout = new(string(req.Body.Layout))
	}

	return PostFormats200.Headers(headers).Body(PostFormats200ApplicationJSON(format))
}

// GetBooksID fails with errNoBook for 404 and with an unknown error for
// 500, which the operation does not declare.
func (booksService) GetBooksID(_ context.Context, req GetBooksIDRequest) GetBooksIDResponse {
	switch req.Path.ID {
	case 404:
		return req.Fail(errNoBook)
	case 500:
		return req.Fail(errors.New("disk is full"))
	default:
		return GetBooksID200.Body(Book{Copies: req.Path.ID, Secret: "kept"})
	}
}

// GetRacks answers with a nil body of the status the request asks for.
func (booksService) GetRacks(_ context.Context, req GetRacksRequest) GetRacksResponse {
	switch req.Query.Kind {
	case GetRacksQueryKindEnumMap:
		return GetRacks201.Body(nil)
	case GetRacksQueryKindEnumMaybe:
		return GetRacks203.Body(nil)
	case GetRacksQueryKindEnumSame:
		// 304 has no body in HTTP, so its reply has no Body step.
		return GetRacks304
	default:
		return GetRacks200.Body(nil)
	}
}

// PostBooksApplicationJSON and PostBooksApplicationXML tell which content
// type got the request. They read ProcessingResult as v1 did, so newServer
// passes their bad requests with PassBadRequests.
func (booksService) PostBooksApplicationJSON(_ context.Context, req PostBooksApplicationJSONRequest) PostBooksResponse {
	b := req.Body

	return seenBook("json", req.ProcessingResult.Err(), Seen{Title: b.Title, Page: b.Copies, Kind: b.Lang})
}

func (booksService) PostBooksApplicationXML(_ context.Context, req PostBooksApplicationXMLRequest) PostBooksResponse {
	return seenBook("xml", req.ProcessingResult.Err(), Seen{Page: req.Body.Copies, Tags: req.Body.Marks})
}

func seenBook(op string, err error, seen Seen) PostBooksResponse {
	if err != nil {
		return PostBooks200.Body(Seen{Op: op + " error"})
	}

	seen.Op = op

	return PostBooks200.Body(seen)
}
