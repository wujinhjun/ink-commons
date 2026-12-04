// Package webhook forwards Ink execution requests to a JSON webhook.
package webhook

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"text/template"
	"time"

	"github.com/google/uuid"
	"github.com/wujinhjun/ink-commons/internal/execution"
	"github.com/wujinhjun/ink-commons/internal/execution/httpagent"
	"github.com/wujinhjun/ink-commons/internal/execution/prompt"
)

type Adapter struct {
	endpoint, token string
	client          http.Client
	template        *template.Template
	appendPrompt    string
}

// New validates the endpoint and compiles the optional prompt template.
func New(endpoint, token, templatePath, appendPrompt string) (*Adapter, error) {
	u, err := execution.Endpoint(endpoint)
	if err != nil || u.ForceQuery ||
		(u.Scheme == "http" && !execution.IsLoopback(u) && !net.ParseIP(u.Hostname()).IsLoopback()) ||
		(u.Scheme == "https" && strings.TrimSpace(token) == "") {
		return nil, fmt.Errorf("INK_WEBHOOK_URL must be loopback HTTP or HTTPS with a bearer token")
	}
	var tmpl *template.Template
	if templatePath != "" {
		text, err := os.ReadFile(templatePath)
		if err != nil {
			return nil, fmt.Errorf("read prompt template: %w", err)
		}
		tmpl, err = template.New("prompt").Option("missingkey=error").Parse(string(text))
		if err != nil {
			return nil, fmt.Errorf("parse prompt template: %w", err)
		}
	}
	return &Adapter{
		endpoint: u.String(),
		token:    token,
		client: http.Client{
			Timeout:       10 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		template:     tmpl,
		appendPrompt: appendPrompt,
	}, nil
}

func (a *Adapter) Handler(provider, token string) http.Handler {
	return httpagent.Handler(token, func(ctx context.Context, req httpagent.Request) (httpagent.Response, error) {
		if req.Route.Provider != provider {
			return httpagent.Response{}, httpagent.Problem(http.StatusBadRequest)
		}
		if req.Operation == "prepare" {
			task := req.Task
			if req.Route.Session != "" || task.Role != "reviewer" || strings.TrimSpace(task.Repository) == "" ||
				req.Allocation != nil || req.Mode != "" || task.RequireSameChannel || task.ReuseDevelopmentThread {
				return httpagent.Response{}, httpagent.Problem(http.StatusBadRequest)
			}
			return httpagent.Response{Session: fmt.Sprintf("ink-review:%s#%d", task.Repository, task.Number)}, nil
		}
		if !req.Route.Valid(false) {
			return httpagent.Response{}, httpagent.Problem(http.StatusBadRequest)
		}
		if err := a.forward(ctx, req); err != nil {
			return httpagent.Response{}, err
		}
		return httpagent.Response{Status: "accepted"}, nil
	})
}

type webhookRoute struct {
	Provider string `json:"provider"`
	Target   string `json:"target"`
	Session  string `json:"session"`
}

type payload struct {
	Event        string                  `json:"event"`
	Operation    string                  `json:"operation"`
	Route        webhookRoute            `json:"route"`
	AgentID      string                  `json:"agent_id"`
	ExternalID   string                  `json:"external_id"`
	Prompt       string                  `json:"prompt"`
	Protocol     *prompt.Protocol        `json:"protocol,omitempty"`
	Task         *execution.Delivery     `json:"task,omitempty"`
	Notification *execution.Notification `json:"notification,omitempty"`
	RequireACK   *bool                   `json:"require_ack,omitempty"`
	Reason       *string                 `json:"reason,omitempty"`
}

func (a *Adapter) forward(ctx context.Context, req httpagent.Request) error {
	event := "ink-commons:"
	var reason *string
	switch req.Operation {
	case "wake":
		event += "task-wake"
		if req.Protocol == nil {
			req.Protocol = prompt.WakeTask(req.Route, *req.Task)
		}
	case "deliver":
		event += req.Task.Role
		if req.Protocol == nil {
			req.Protocol = prompt.Deliver(*req.Task)
		}
	case "notify":
		event += req.Notification.Event
		if req.Protocol == nil {
			req.Protocol = prompt.Notify(*req.Notification, *req.RequireACK)
		}
	case "blocked_notice":
		event += "task-blocked"
		reason = &req.Reason
		if req.Protocol == nil {
			req.Protocol = prompt.BlockedNotice(*req.Task, req.Reason)
		}
	default:
		return httpagent.Problem(http.StatusBadRequest)
	}

	instructions := req.Protocol.Instructions
	if a.template != nil {
		var rendered bytes.Buffer
		data := struct {
			Event string
			httpagent.Request
		}{event, req}
		if err := a.template.Execute(&rendered, data); err != nil {
			return httpagent.Problem(http.StatusInternalServerError)
		}
		instructions = rendered.String()
	} else if a.appendPrompt != "" {
		if instructions != "" {
			instructions += "\n\n"
		}
		instructions += a.appendPrompt
	}

	body, err := json.Marshal(payload{
		Event: event, Operation: req.Operation,
		Route:   webhookRoute{req.Route.Provider, req.Route.Target, req.Route.Session},
		AgentID: req.Route.Target, ExternalID: req.Route.Session,
		Prompt: instructions, Protocol: req.Protocol,
		Task: req.Task, Notification: req.Notification, RequireACK: req.RequireACK, Reason: reason,
	})
	if err != nil {
		return err
	}

	var id string
	if req.Notification != nil {
		id = req.Notification.EventID
	} else {
		id = req.Task.AttemptID
		if id == "" {
			id = req.Task.TaskID
		}
	}
	key, err := deliveryKey(id, body)
	if err != nil {
		return err
	}
	return a.post(ctx, event, key, body)
}

func deliveryKey(id string, body []byte) (string, error) {
	if id == "" {
		random, err := uuid.NewRandom()
		return random.String(), err
	}
	// The body includes the event, target, session and rendered prompt. Hash
	// the remaining fields too, so a template can omit mutable payload data.
	hash := sha256.New()
	fmt.Fprintf(hash, "%q\n", id)
	hash.Write(body)
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func (a *Adapter) post(ctx context.Context, event, key string, body []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Ink-Event", event)
	req.Header.Set("X-Ink-Delivery", key)
	if a.token != "" {
		req.Header.Set("Authorization", "Bearer "+a.token)
	}
	res, err := a.client.Do(req)
	if err != nil {
		return upstreamFailure(err)
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusBadRequest, http.StatusForbidden, http.StatusNotFound, http.StatusConflict,
		http.StatusGone, http.StatusTooManyRequests, http.StatusGatewayTimeout:
		return httpagent.Problem(res.StatusCode)
	case http.StatusOK, http.StatusAccepted:
	default:
		return httpagent.Problem(http.StatusBadGateway)
	}

	const limit = 1 << 20
	data, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil {
		return upstreamFailure(err)
	}
	var ack struct {
		Status json.RawMessage `json:"status"`
		ID     json.RawMessage `json:"id"`
	}
	if len(data) <= limit && json.Unmarshal(data, &ack) == nil {
		var status, id string
		if (res.StatusCode == http.StatusOK && json.Unmarshal(ack.Status, &status) == nil && status == "accepted") ||
			(json.Unmarshal(ack.ID, &id) == nil && strings.TrimSpace(id) != "") {
			return nil
		}
	}
	return httpagent.Problem(http.StatusBadGateway)
}

func upstreamFailure(err error) httpagent.Problem {
	if os.IsTimeout(err) {
		return httpagent.Problem(http.StatusGatewayTimeout)
	}
	return httpagent.Problem(http.StatusBadGateway)
}
