package ccconnect

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/google/uuid"

	"github.com/wujinhjun/ink-commons/internal/execution"
	"github.com/wujinhjun/ink-commons/internal/execution/prompt"
)

const Name = "cc-connect"

type Executor struct {
	client       *http.Client
	endpoint     string
	token        string
	discordToken string
}

var _ execution.Executor = (*Executor)(nil)
var _ execution.PreparationValidator = (*Executor)(nil)

func New(client *http.Client, endpoint, token, discordToken string) (*Executor, error) {
	if endpoint != "" {
		u, err := execution.Endpoint(endpoint)
		if err != nil || !execution.IsLoopback(u) || u.Scheme != "http" || token == "" {
			return nil, fmt.Errorf("cc_connect_url requires a loopback HTTP endpoint and INK_CC_CONNECT_TOKEN")
		}
	}
	return &Executor{client: client, endpoint: endpoint, token: token, discordToken: discordToken}, nil
}

func snowflake(value string) bool {
	return value != "" && strings.Trim(value, "0123456789") == ""
}

// ValidateDelivery distinguishes configured delivery from historical origins,
// which remain valid even when the webhook endpoint has been removed.
func (e *Executor) ValidateDelivery() error {
	if e.endpoint == "" || e.token == "" {
		return fmt.Errorf("configure cc_connect_url and INK_CC_CONNECT_TOKEN for reviewer delivery")
	}
	return nil
}

func (e *Executor) Validate(route execution.Route, allocate bool) error {
	if route.Session == "" {
		if !allocate || (route.Parent != "" && !snowflake(route.Parent)) || e.discordToken == "" {
			return fmt.Errorf("new cc-connect session requires INK_DISCORD_TOKEN and a valid parent or development conversation")
		}
		return nil
	}
	_, err := discordChannel(route.Session)
	return err
}

func (e *Executor) Prepare(ctx context.Context, route execution.Route, task execution.Delivery) (string, error) {
	if route.Session != "" {
		return route.Session, nil
	}
	placement, err := e.resolveReviewPlacement(ctx, route, task)
	if err != nil {
		return "", err
	}
	if placement.Session != "" {
		return placement.Session, nil
	}
	return e.CreateConversation(ctx, threadAllocation(*placement, task, ""))
}

// ValidatePreparation performs the local checks that can be reported immediately
// by assignment, without a Discord request or allocating a session.
func (e *Executor) ValidatePreparation(route execution.Route, task execution.Delivery) error {
	if task.RequireSameChannel {
		if e.discordToken == "" {
			return fmt.Errorf("require_same_channel needs INK_DISCORD_TOKEN")
		}
		if task.Source == nil || task.Source.Provider != route.Provider {
			return fmt.Errorf("require_same_channel needs a Discord development conversation")
		}
		if _, err := discordChannel(task.Source.Session); err != nil {
			return fmt.Errorf("invalid development conversation: %w", err)
		}
	}
	if route.Session == "" && route.Parent == "" && task.ReuseDevelopmentThread {
		if task.Source == nil || task.Source.Provider != route.Provider {
			return fmt.Errorf("thread reuse requires a Discord development source")
		}
		if task.Source.Target == route.Target {
			return fmt.Errorf("thread reuse requires a different reviewer project to preserve independent contexts")
		}
		_, err := discordChannel(task.Source.Session)
		return err
	}
	if route.Session != "" || route.Parent != "" {
		return nil
	}
	if task.Source == nil || task.Source.Provider != route.Provider {
		return fmt.Errorf("new review session needs a Discord development conversation or an explicit parent")
	}
	if _, err := discordChannel(task.Source.Session); err != nil {
		return fmt.Errorf("invalid development conversation: %w", err)
	}
	return nil
}

// ResolveReviewPlacement performs Discord reads before reserving an execution
// or sending a thread creation request.
func (e *Executor) ResolveReviewPlacement(ctx context.Context, route execution.Route, task execution.Delivery) (*execution.ReviewPlacement, error) {
	if err := e.ValidatePreparation(route, task); err != nil {
		return nil, err
	}
	if route.Session == "" {
		return e.resolveReviewPlacement(ctx, route, task)
	}
	actual, err := e.reviewSessionChannel(ctx, route.Session)
	if err != nil {
		return nil, fmt.Errorf("read review conversation: %w", err)
	}
	result := &execution.ReviewPlacement{Session: route.Session, Parent: actual}
	if task.RequireSameChannel {
		result.SourceParent, _, err = e.developmentConversation(ctx, task.Source.Session)
	}
	return result, err
}

func (e *Executor) resolveReviewPlacement(ctx context.Context, route execution.Route, task execution.Delivery) (*execution.ReviewPlacement, error) {
	if task.ReuseDevelopmentThread && route.Parent == "" {
		if err := e.ValidatePreparation(route, task); err != nil {
			return nil, err
		}
		parent, err := e.publicDevelopmentThread(ctx, *task.Source)
		if err != nil {
			return nil, fmt.Errorf("reuse development thread: %w", err)
		}
		return &execution.ReviewPlacement{Session: task.Source.Session, Parent: parent, SourceParent: parent}, nil
	}
	placement := &execution.ReviewPlacement{Parent: route.Parent}
	if source := task.Source; source != nil && source.Provider == route.Provider {
		parent, name, err := e.developmentConversation(ctx, source.Session)
		if err != nil {
			if task.RequireSameChannel || route.Parent == "" {
				return nil, err
			}
			return placement, nil
		}
		placement.SourceParent = parent
		if placement.Parent == "" {
			placement.Parent = parent
		}
		placement.DevelopmentName = name
	}
	return placement, nil
}

func (e *Executor) reviewSessionChannel(ctx context.Context, session string) (string, error) {
	id, err := discordChannel(session)
	if err != nil {
		return "", err
	}
	channel, err := e.readDiscordChannel(ctx, id)
	if err != nil {
		return "", fmt.Errorf("read review conversation: %w", err)
	}
	switch channel.Type {
	case 0:
		return id, nil
	case 10, 11, 12:
		if snowflake(channel.Parent) {
			return channel.Parent, nil
		}
	}
	return "", fmt.Errorf("review conversation has no valid text-channel destination")
}

type discordConversation struct {
	Guild  string `json:"guild_id"`
	ID     string `json:"id"`
	Type   int    `json:"type"`
	Parent string `json:"parent_id"`
	Name   string `json:"name"`
}

func (e *Executor) readDiscordChannel(ctx context.Context, id string) (discordConversation, error) {
	var channel discordConversation
	err := execution.GetJSON(ctx, e.client, "https://discord.com/api/v10/channels/"+id, "Bot "+e.discordToken, &channel)
	if err == nil && channel.ID != id {
		err = fmt.Errorf("Discord returned an invalid conversation")
	}
	return channel, err
}

func (e *Executor) developmentConversation(ctx context.Context, session string) (string, string, error) {
	channelID, err := discordChannel(session)
	if err != nil {
		return "", "", fmt.Errorf("invalid development conversation: %w", err)
	}
	channel, err := e.readDiscordChannel(ctx, channelID)
	if err != nil {
		return "", "", fmt.Errorf("read development conversation %s: %w", channelID, err)
	}
	if strings.TrimSpace(channel.Name) == "" {
		return "", "", fmt.Errorf("Discord returned an invalid development conversation")
	}
	parent := channel.ID
	switch channel.Type {
	case 11:
		parent = channel.Parent
	case 0: // A development session in a normal text channel.
	case 10:
		return "", "", fmt.Errorf("automatic review placement does not support announcement threads; specify an explicit text-channel parent")
	case 12:
		return "", "", fmt.Errorf("automatic review placement does not support private threads; specify an explicit public review parent or an existing review session")
	default:
		return "", "", fmt.Errorf("development conversation must be a public Discord thread or text channel")
	}
	if !snowflake(parent) {
		return "", "", fmt.Errorf("development conversation has no valid parent channel")
	}
	if channel.Type == 11 {
		parentChannel, err := e.readDiscordChannel(ctx, parent)
		if err != nil {
			return "", "", fmt.Errorf("read development parent channel %s: %w", parent, err)
		}
		if parentChannel.Type != 0 {
			return "", "", fmt.Errorf("automatic review placement requires a text-channel parent; forum, media and announcement parents are unsupported")
		}
	}
	return parent, channel.Name, nil
}

func (e *Executor) Deliver(ctx context.Context, route execution.Route, task execution.Delivery) error {
	if e.endpoint == "" {
		return fmt.Errorf("cc-connect endpoint is not configured")
	}
	return e.sendPrompt(ctx, route, "ink-commons:"+task.Role, prompt.Deliver(task).Instructions, task.AttemptID)
}

func (e *Executor) Notify(ctx context.Context, route execution.Route, n execution.Notification, requireACK bool) error {
	if n.Event != "review_approved" && n.Event != "pr_merged" {
		return fmt.Errorf("unsupported cc-connect notification event %q", n.Event)
	}
	if err := e.ValidateDelivery(); err != nil {
		return err
	}
	if err := e.Validate(route, false); err != nil {
		return err
	}
	return e.sendPrompt(ctx, route, "ink-commons:"+n.Event, prompt.Notify(n, requireACK).Instructions, n.EventID)
}

func (e *Executor) sendPrompt(ctx context.Context, route execution.Route, event, prompt, deliveryID string) error {
	var key string
	if deliveryID == "" {
		id, err := uuid.NewRandom()
		if err != nil {
			return fmt.Errorf("generate cc-connect delivery ID: %w", err)
		}
		key = id.String()
	} else {
		// Craftworks rejects reuse of a key with a changed payload. A retry can
		// carry a refreshed merge observation or a different destination.
		digest := sha256.Sum256([]byte(fmt.Sprintf("%q %q %q %q %q", deliveryID, event, route.Target, route.Session, prompt)))
		key = hex.EncodeToString(digest[:])
	}
	headers := http.Header{"X-Ink-Event": {event}, "X-Ink-Delivery": {key}}
	body := map[string]string{"project": route.Target, "session_key": route.Session, "prompt": prompt, "event": event}
	var ack struct {
		Status string          `json:"status"`
		ID     json.RawMessage `json:"id"`
	}
	if err := execution.PostJSONWithHeaders(ctx, e.client, e.endpoint, "Bearer "+e.token, headers, body, &ack); err != nil {
		return err
	}
	if ack.Status == "accepted" {
		return nil
	}
	var id string
	if json.Unmarshal(ack.ID, &id) == nil && strings.TrimSpace(id) != "" {
		return nil
	}
	return fmt.Errorf("cc-connect did not accept the task")
}

// Discord sessions can optionally carry a user ID after the channel ID.
func discordChannel(session string) (string, error) {
	platform, rest, ok := strings.Cut(session, ":")
	channel, user, hasUser := strings.Cut(rest, ":")
	if !ok || platform != "discord" || !snowflake(channel) || (hasUser && !snowflake(user)) {
		return "", fmt.Errorf("invalid cc-connect Discord session")
	}
	return channel, nil
}

func (e *Executor) WakeTask(ctx context.Context, route execution.Route, task execution.Delivery) error {
	if err := e.ValidateDelivery(); err != nil {
		return err
	}
	if err := e.Validate(route, false); err != nil {
		return err
	}
	return e.sendPrompt(ctx, route, "ink-commons:task-wake", prompt.WakeTask(route, task).Instructions, task.AttemptID)
}

func (e *Executor) NotifyTaskBlocked(ctx context.Context, session string, task execution.Delivery, reason string) error {
	channel, err := discordChannel(session)
	if err != nil {
		return err
	}
	if e.discordToken == "" {
		return fmt.Errorf("configure INK_DISCORD_TOKEN for task_blocked notifications")
	}
	digest := sha256.Sum256([]byte("task.blocked:" + task.TaskID))
	body := map[string]any{
		"content":          prompt.BlockedNotice(task, reason).Instructions,
		"allowed_mentions": map[string]any{"parse": []string{}},
		"nonce":            hex.EncodeToString(digest[:12]),
		"enforce_nonce":    true,
	}
	var message struct {
		ID string `json:"id"`
	}
	if err := execution.PostJSON(ctx, e.client, "https://discord.com/api/v10/channels/"+channel+"/messages", "Bot "+e.discordToken, body, &message); err != nil {
		return err
	}
	if !snowflake(message.ID) {
		return fmt.Errorf("Discord returned an invalid message ID")
	}
	return nil
}
