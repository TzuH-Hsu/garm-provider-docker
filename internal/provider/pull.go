package provider

import (
	"encoding/json"
	"errors"
	"io"
	"regexp"
)

// pullMessage is the part of a pull progress message that reports a failure. The daemon
// fills both fields; error is the older one.
type pullMessage struct {
	Error       string `json:"error"`
	ErrorDetail *struct {
		Message string `json:"message"`
	} `json:"errorDetail"`
}

// failure returns the reason the message reports, or "" for a progress message.
func (m pullMessage) failure() string {
	switch {
	case m.ErrorDetail == nil:
		return m.Error
	case m.ErrorDetail.Message != "":
		return m.ErrorDetail.Message
	case m.Error != "":
		return m.Error
	default:
		return "the Docker daemon gave no reason"
	}
}

var (
	// quotedURLQuery matches a URL that Go printed with %q and that has a query, up to
	// the closing quote: such a query can hold spaces, apostrophes and escaped quotes.
	quotedURLQuery = regexp.MustCompile(`("https?://[^"?]+)\?(?:[^"\\]|\\.)*`)
	// urlQuery matches any other URL that has a query, up to the next space or quote.
	urlQuery = regexp.MustCompile(`(https?://[^\s"'?]+)\?[^\s"']*`)
)

// hideURLQueries removes the queries of the URLs in s. Registries redirect layer
// downloads to signed URLs, and the daemon quotes the URL when a download fails.
func hideURLQueries(s string) string {
	s = quotedURLQuery.ReplaceAllString(s, "${1}?...")
	return urlQuery.ReplaceAllString(s, "${1}?...")
}

// waitForPull reads a pull's progress stream to its end, which is when the pull is done,
// and returns the failure it reports. Once the daemon has sent progress, the response is
// already a 200, so a failure after that arrives only as a message in the stream. A
// stream that ends inside a message is an error too.
//
// The docker module's jsonmessage package does the same, but it would link terminal
// packages into the provider for output nobody sees.
func waitForPull(stream io.Reader) error {
	dec := json.NewDecoder(stream)
	for {
		var msg pullMessage
		if err := dec.Decode(&msg); errors.Is(err, io.EOF) {
			return nil
		} else if err != nil {
			return err
		}
		if reason := msg.failure(); reason != "" {
			return errors.New(hideURLQueries(reason))
		}
	}
}
