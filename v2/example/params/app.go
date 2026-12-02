package params

import (
	"context"
)

type booksService struct{}

// GetBooks returns the parsed parameters, or the parse error through the
// default response.
func (booksService) GetBooks(_ context.Context, req GetBooksRequest) GetBooksResponse {
	if err := req.ProcessingResult.Err(); err != nil {
		return GetBooksDefault.Status(400).Body(Problem{Error: err.Error()})
	}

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

// PostBooksApplicationJson and PostBooksApplicationXml tell which content
// type got the request.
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
