package frontend

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/openfloorcontrol/ofc/floor"
	"github.com/openfloorcontrol/ofc/secret"
)

// RemoteSession is a SessionClient for a session on an ofc web server
// (`ofc run --web`), reached through its HTTP API.
type RemoteSession struct {
	base   string        // e.g. https://host:port
	token  secret.Source // fetched for every request; nil: none
	floor  string
	id     string
	info   FloorInfo
	hist   []floor.ChatMessage
	events chan floor.TaggedEvent
	cancel context.CancelFunc
}

// NewRemoteSession connects to floor floorID on the server at base. With
// floorID empty, the server must serve exactly one floor, which is used.
// With sessionID empty, it starts a new session there. token is fetched
// for every request and sent as a Bearer token.
func NewRemoteSession(base string, token secret.Source, floorID, sessionID string) (*RemoteSession, error) {
	r := &RemoteSession{base: strings.TrimSuffix(base, "/"), token: token, floor: floorID, id: sessionID}

	if r.floor == "" {
		if err := r.pickOnlyFloor(); err != nil {
			return nil, err
		}
	}
	if r.id == "" {
		var created struct{ ID string }
		if err := r.do("POST", r.floorPath("/sessions"), nil, &created); err != nil {
			return nil, fmt.Errorf("create session: %w", err)
		}
		r.id = created.ID
	}
	if err := r.loadInfo(); err != nil {
		return nil, err
	}

	var history struct {
		Messages []struct {
			Seq         uint64             `json:"seq"`
			From        string             `json:"from"`
			Content     string             `json:"content"`
			Attachments []floor.Attachment `json:"attachments"`
		} `json:"messages"`
	}
	if err := r.do("GET", r.sessionPath("/messages"), nil, &history); err != nil {
		return nil, fmt.Errorf("load session %s: %w", r.id, err)
	}
	var lastSeq uint64
	for _, m := range history.Messages {
		r.hist = append(r.hist, floor.ChatMessage{From: m.From, Content: m.Content, Attachments: m.Attachments})
		lastSeq = m.Seq
	}

	ctx, cancel := context.WithCancel(context.Background())
	r.cancel = cancel
	resp, err := r.request(ctx, "GET", r.sessionPath(fmt.Sprintf("/events?last_event_id=%d", lastSeq)), nil, "")
	if err != nil {
		cancel()
		return nil, fmt.Errorf("open event stream: %w", err)
	}
	r.events = make(chan floor.TaggedEvent, 64)
	go r.readEvents(ctx, resp.Body)
	return r, nil
}

func (r *RemoteSession) ID() string                       { return r.id }
func (r *RemoteSession) Info() FloorInfo                  { return r.info }
func (r *RemoteSession) History() []floor.ChatMessage     { return r.hist }
func (r *RemoteSession) Events() <-chan floor.TaggedEvent { return r.events }
func (r *RemoteSession) Close()                           { r.cancel() }

func (r *RemoteSession) PostUserInput(in floor.UserInput) error {
	type ref struct {
		ID   string `json:"id"`
		Name string `json:"name,omitempty"`
	}
	req := struct {
		Content     string `json:"content"`
		Attachments []ref  `json:"attachments,omitempty"`
	}{Content: in.Text}
	for _, a := range in.Attachments {
		req.Attachments = append(req.Attachments, ref{ID: a.ID, Name: a.Name})
	}
	body, _ := json.Marshal(req)
	return r.do("POST", r.sessionPath("/messages"), body, nil)
}

func (r *RemoteSession) AttachImage(name string, data []byte) (floor.Attachment, error) {
	var att floor.Attachment
	path := r.sessionPath("/attachments?name=" + url.QueryEscape(name))
	resp, err := r.request(context.Background(), "POST", path, data, "application/octet-stream")
	if err != nil {
		return att, err
	}
	defer resp.Body.Close()
	err = json.NewDecoder(resp.Body).Decode(&att)
	return att, err
}

func (r *RemoteSession) loadInfo() error {
	var agents struct {
		FloorName   string `json:"floor_name"`
		Description string `json:"description"`
		Agents      []struct {
			ID string `json:"id"`
		} `json:"agents"`
	}
	if err := r.do("GET", r.floorPath("/agents"), nil, &agents); err != nil {
		return fmt.Errorf("load floor info: %w", err)
	}
	var furniture struct {
		Furniture []struct {
			Name string `json:"name"`
		} `json:"furniture"`
	}
	if err := r.do("GET", r.floorPath("/furniture"), nil, &furniture); err != nil {
		return fmt.Errorf("load furniture: %w", err)
	}
	r.info = FloorInfo{Name: agents.FloorName, Description: agents.Description}
	for _, a := range agents.Agents {
		r.info.Agents = append(r.info.Agents, a.ID)
	}
	for _, f := range furniture.Furniture {
		r.info.Furniture = append(r.info.Furniture, f.Name)
	}
	return nil
}

// readEvents decodes the SSE stream into Events until it ends or Close.
func (r *RemoteSession) readEvents(ctx context.Context, body io.ReadCloser) {
	defer body.Close()
	defer close(r.events)
	lines := bufio.NewScanner(body)
	lines.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for lines.Scan() {
		data, ok := strings.CutPrefix(lines.Text(), "data: ")
		if !ok {
			continue
		}
		ev, err := floor.ParseEventJSON([]byte(data))
		if err != nil {
			continue // an event type this client doesn't know
		}
		select {
		case r.events <- ev:
		case <-ctx.Done():
			return
		}
	}
}

// pickOnlyFloor sets r.floor to the server's floor, if it serves exactly
// one.
func (r *RemoteSession) pickOnlyFloor() error {
	var list struct {
		Floors []struct {
			ID string `json:"id"`
		} `json:"floors"`
	}
	if err := r.do("GET", "/api/v1/floors", nil, &list); err != nil {
		return fmt.Errorf("list floors: %w", err)
	}
	if len(list.Floors) != 1 {
		ids := make([]string, len(list.Floors))
		for i, f := range list.Floors {
			ids[i] = f.ID
		}
		return fmt.Errorf("the server has %d floors (%s): name one with ?floor=", len(ids), strings.Join(ids, ", "))
	}
	r.floor = list.Floors[0].ID
	return nil
}

func (r *RemoteSession) floorPath(suffix string) string {
	return "/api/v1/floors/" + url.PathEscape(r.floor) + suffix
}

func (r *RemoteSession) sessionPath(suffix string) string {
	return r.floorPath("/sessions/" + url.PathEscape(r.id) + suffix)
}

// do sends a request and decodes a JSON response into out (if non-nil).
func (r *RemoteSession) do(method, path string, body []byte, out any) error {
	resp, err := r.request(context.Background(), method, path, body, "application/json")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if out == nil {
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// request sends a request with the Bearer token and fails on non-2xx.
// contentType applies when there is a body.
func (r *RemoteSession) request(ctx context.Context, method, path string, body []byte, contentType string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, r.base+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", contentType)
	}
	token, err := r.token.Get(ctx)
	if err != nil {
		return nil, fmt.Errorf("token: %w", err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		msg, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return nil, fmt.Errorf("%s %s: %s: %s", method, path, resp.Status, strings.TrimSpace(string(msg)))
	}
	return resp, nil
}
