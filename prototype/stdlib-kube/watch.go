package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
)

// Event is one watch event. Relist is a type of this client's own: it precedes
// the items of a fresh list, telling the consumer to drop what it held, since
// deletions between the old watch and the new list are never delivered.
type Event struct {
	Type   string          `json:"type"`
	Object json.RawMessage `json:"object"`
}

const Relist = "RELIST"

var errStop = errors.New("stop watching")

type meta struct {
	Metadata struct {
		Name            string            `json:"name"`
		ResourceVersion string            `json:"resourceVersion"`
		Annotations     map[string]string `json:"annotations"`
	} `json:"metadata"`
}

// Watch lists path, then follows it until fn returns an error; errStop ends it
// without one. A non-empty rv skips the first list and resumes from there.
func (c *Client) Watch(ctx context.Context, path string, q url.Values, rv string, fn func(Event) error) error {
	for {
		if rv == "" {
			var list struct {
				meta
				Items []json.RawMessage `json:"items"`
			}
			if err := c.do(ctx, "GET", path, q, "", nil, &list); err != nil {
				return err
			}
			if err := fn(Event{Type: Relist}); err != nil {
				return err
			}
			for _, item := range list.Items {
				if err := fn(Event{Type: "ADDED", Object: item}); err != nil {
					return err
				}
			}
			rv = list.Metadata.ResourceVersion
		}
		var err error
		rv, err = c.watchOnce(ctx, path, q, rv, fn)
		var status *StatusError
		if errors.As(err, &status) && status.Code == http.StatusGone {
			rv = "" // the server compacted past rv: only a list recovers
		} else if errors.Is(err, errStop) {
			return nil
		} else if err != nil {
			return err
		}
	}
}

// watchOnce follows one watch request and returns the last resourceVersion it
// saw. The server ends a watch on its own after 30 to 60 minutes; that is a
// nil error, and the caller watches again from the returned version.
func (c *Client) watchOnce(ctx context.Context, path string, q url.Values, rv string, fn func(Event) error) (string, error) {
	wq := url.Values{"watch": {"1"}, "resourceVersion": {rv}, "allowWatchBookmarks": {"true"}}
	for k, v := range q {
		wq[k] = v
	}
	req, err := c.request(ctx, "GET", path, wq, "", nil)
	if err != nil {
		return rv, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return rv, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return rv, statusError(resp)
	}
	dec := json.NewDecoder(resp.Body)
	for {
		var ev Event
		if err := dec.Decode(&ev); errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return rv, nil
		} else if err != nil {
			return rv, err
		}
		if ev.Type == "ERROR" {
			status := &StatusError{}
			json.Unmarshal(ev.Object, status)
			return rv, status
		}
		var m meta
		json.Unmarshal(ev.Object, &m)
		rv = m.Metadata.ResourceVersion
		if ev.Type == "BOOKMARK" {
			continue
		}
		if err := fn(ev); err != nil {
			return rv, err
		}
	}
}
