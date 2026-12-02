package params

import (
	"context"
	"errors"

	"github.com/mikekonan/go-oas3/v2/oas"
)

var errNoBook = errors.New("no such book")

// byErr is the classifier of the service: the one place that maps its
// errors to classes.
var byErr = oas.ClassifierFunc(func(err error) oas.Class {
	if errors.Is(err, errNoBook) {
		return oas.NotFound
	}

	return 0
})

type (
	booksService struct{}
	errorBodies  struct{}
)

// Problem builds every error body of the spec. The policy of the operation
// has already decided what f shows.
func (errorBodies) Problem(f oas.Failure) Problem {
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

// GetBooksID fails with errNoBook for 404 and with an unknown error for
// 500, which the operation does not declare.
func (booksService) GetBooksID(_ context.Context, req GetBooksIDRequest) GetBooksIDResponse {
	switch req.Path.ID {
	case 404:
		return req.Fail(errNoBook)
	case 500:
		return req.Fail(errors.New("disk is full"))
	default:
		return GetBooksID200.Body(Book{Copies: req.Path.ID})
	}
}

// PostBooksApplicationJson and PostBooksApplicationXml tell which content
// type got the request. They read ProcessingResult as v1 did, so newServer
// passes their bad requests with PassBadRequests.
func (booksService) PostBooksApplicationJson(_ context.Context, req PostBooksApplicationJsonRequest) PostBooksResponse {
	return seenBook("json", req.ProcessingResult.Err(), req.Body)
}

func (booksService) PostBooksApplicationXml(_ context.Context, req PostBooksApplicationXmlRequest) PostBooksResponse {
	return seenBook("xml", req.ProcessingResult.Err(), req.Body)
}

func seenBook(op string, err error, b Book) PostBooksResponse {
	if err != nil {
		return PostBooks200.Body(Seen{Op: op + " error"})
	}

	return PostBooks200.Body(Seen{Op: op, Title: b.Title, Page: b.Copies})
}
