// Package webhook forwards Ink execution requests to a JSON webhook.
package webhook

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"text/template"
	"time"

	"github.com/google/uuid"
	"github.com/wujinhjun/ink-commons/internal/execution"
	"github.com/wujinhjun/ink-commons/internal/execution/httpagent"
	"github.com/wujinhjun/ink-commons/internal/execution/prompt"
)

type Adapter struct {
	endpoint, token, secret string
	client                  http.Client
	now                     func() time.Time
	template                *template.Template
	appendPrompt            string
}

// New validates the endpoint and compiles the optional prompt template.
func New(endpoint, token, secret, templatePath, appendPrompt string) (*Adapter, error) {
	u, err := execution.Endpoint(endpoint)
	if err != nil || u.ForceQuery ||
		(u.Scheme == "http" && !execution.IsLoopback(u) && !net.ParseIP(u.Hostname()).IsLoopback()) ||
		(u.Scheme == "https" && strings.TrimSpace(token) == "" && secret == "") {
		return nil, fmt.Errorf("INK_WEBHOOK_URL must be loopback HTTP or HTTPS with INK_WEBHOOK_TOKEN or INK_WEBHOOK_SECRET")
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
		secret:   secret,
		client: http.Client{
			Timeout:       10 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		now:          time.Now,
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
	Version      int                     `json:"version"`
	Event        string                  `json:"event"`
	Operation    string                  `json:"operation"`
	Route        webhookRoute            `json:"route"`
	Prompt       string                  `json:"prompt"`
	Protocol     *prompt.Protocol        `json:"protocol"`
	Task         *execution.Delivery     `json:"task,omitempty"`
	Notification *execution.Notification `json:"notification,omitempty"`
	RequireACK   *bool                   `json:"require_ack,omitempty"`
	Reason       *string                 `json:"reason,omitempty"`
}

func (a *Adapter) forward(ctx context.Context, req httpagent.Request) error {
	if req.Task != nil {
		task := *req.Task
		if req.Operation == "deliver" && (task.ContextBefore != "" ||
			(req.Protocol != nil && req.Protocol.Commands != nil && req.Protocol.Commands.ContextCommand != "")) {
			// The supplied instructions may already contain the history cutoff.
			// Rebuild the guidance from the trimmed task below.
			req.Protocol = nil
		}
		task.Source = nil
		task.RequireSameChannel = false
		task.ReuseDevelopmentThread = false
		task.ContextBefore = ""
		req.Task = &task
	}

	event := "ink-commons:"
	var reason *string
	switch req.Operation {
	case "wake":
		event += "task-wake"
		if req.Protocol == nil {
			req.Protocol = prompt.WakeTask(req.Route, *req.Task)
		}
	case "deliver":
		event += "task-deliver:" + req.Task.Role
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
		Version: 1, Event: event, Operation: req.Operation,
		Route:  webhookRoute{req.Route.Provider, req.Route.Target, req.Route.Session},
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
	req.Header.Set("X-Ink-Event", event)
	req.Header.Set("X-Ink-Delivery", key)
	timestamp := strconv.FormatInt(a.now().Unix(), 10)
	req.Header.Set("X-Ink-Timestamp", timestamp)
	if a.secret != "" {
		mac := hmac.New(sha256.New, []byte(a.secret))
		io.WriteString(mac, timestamp+".")
		mac.Write(body)
		req.Header.Set("X-Ink-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	}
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
		http.StatusGone, http.StatusUnprocessableEntity, http.StatusTooManyRequests, http.StatusGatewayTimeout:
		return httpagent.Problem(res.StatusCode)
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return httpagent.Problem(http.StatusBadGateway)
	}

	if _, err := io.Copy(io.Discard, io.LimitReader(res.Body, 64<<10)); err != nil {
		return upstreamFailure(err)
	}
	return nil
}

func upstreamFailure(err error) httpagent.Problem {
	if os.IsTimeout(err) {
		return httpagent.Problem(http.StatusGatewayTimeout)
	}
	return httpagent.Problem(http.StatusBadGateway)
}
