package client

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
)

// Event is one parsed Server-Sent Event.
type Event struct {
	Type string
	Data string
	ID   string
}

// StreamError reports a non-200 response when opening an SSE stream.
type StreamError struct {
	StatusCode int
	Body       string
}

func (e *StreamError) Error() string {
	return fmt.Sprintf("unexpected stream status %d: %s", e.StatusCode, e.Body)
}

// SSEStream exposes parsed events from one open SSE response.
type SSEStream struct {
	body      io.ReadCloser
	cancel    context.CancelFunc
	closeOnce sync.Once
	done      chan struct{}
	results   chan sseResult
}

type sseResult struct {
	event Event
	err   error
}

// StreamMatch opens GET /api/matches/{id}/stream and returns a stream reader.
func (c *Client) StreamMatch(ctx context.Context, matchID string) (*SSEStream, error) {
	streamCtx, cancel := context.WithCancel(ctx)
	req, err := c.newRequest(streamCtx, http.MethodGet, "/api/matches/"+url.PathEscape(matchID)+"/stream", nil)
	if err != nil {
		cancel()
		return nil, err
	}
	req.Header.Set("Accept", "text/event-stream")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		cancel()
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(resp.Body)
		if err := resp.Body.Close(); err != nil {
			cancel()
			return nil, fmt.Errorf("close stream response body: %w", err)
		}
		cancel()
		return nil, &StreamError{StatusCode: resp.StatusCode, Body: strings.TrimSpace(string(raw))}
	}
	stream := &SSEStream{
		body:    resp.Body,
		cancel:  cancel,
		done:    make(chan struct{}),
		results: make(chan sseResult, 32),
	}
	go stream.read()
	return stream, nil
}

func (s *SSEStream) read() {
	defer close(s.results)
	scanner := bufio.NewScanner(s.body)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)

	var event Event
	var data []string
	dispatch := func() bool {
		if event.Type == "" && len(data) == 0 {
			return true
		}
		event.Data = strings.Join(data, "\n")
		select {
		case s.results <- sseResult{event: event}:
			event = Event{}
			data = nil
			return true
		case <-s.done:
			return false
		}
	}

	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			if !dispatch() {
				return
			}
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		field, value, found := strings.Cut(line, ":")
		if !found {
			value = ""
		} else if strings.HasPrefix(value, " ") {
			value = value[1:]
		}
		switch field {
		case "event":
			event.Type = value
		case "data":
			data = append(data, value)
		case "id":
			event.ID = value
		}
	}
	if event.Type != "" || len(data) > 0 {
		if !dispatch() {
			return
		}
	}

	err := scanner.Err()
	if err == nil {
		err = io.EOF
	}
	select {
	case s.results <- sseResult{err: err}:
	case <-s.done:
	}
}

// Next returns the next event, the stream's terminal error (io.EOF on a clean
// server close), or ctx.Err() when ctx ends first.
func (s *SSEStream) Next(ctx context.Context) (Event, error) {
	select {
	case result, ok := <-s.results:
		if !ok {
			return Event{}, io.EOF
		}
		if result.err != nil {
			return Event{}, result.err
		}
		return result.event, nil
	case <-ctx.Done():
		return Event{}, ctx.Err()
	}
}

// Close cancels the request and closes the response body.
func (s *SSEStream) Close() error {
	var err error
	s.closeOnce.Do(func() {
		close(s.done)
		s.cancel()
		err = s.body.Close()
	})
	return err
}
