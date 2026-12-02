package tools

import (
	"context"
	"encoding/json"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/torch817/mcp-gpt-load/internal/artifacts"
	"github.com/torch817/mcp-gpt-load/internal/client"
)

// Stage is the documented credential-stage view. Unknown fields are preserved
// in the envelope data; the typed fields below are the ones rc.67 guarantees.
type Stage struct {
	StageID        string `json:"stage_id"`
	Status         string `json:"status"`
	ChannelID      string `json:"channel_id,omitempty"`
	ConnectionType string `json:"connection_type,omitempty"`
	ExpiresAtMS    *int64 `json:"expires_at_ms,omitempty"`
	PollIntervalMS *int64 `json:"poll_interval_ms,omitempty"`
	NextPollAtMS   *int64 `json:"next_poll_at_ms,omitempty"`
	VerificationUR string `json:"verification_uri,omitempty"`
	UserCode       string `json:"user_code,omitempty"`
	RedirectURI    string `json:"redirect_uri,omitempty"`
}

func stageIDParam(name, id string) (map[string]string, error) {
	id = strings.TrimSpace(id)
	if id == "" || len(id) > 200 {
		return nil, toolErr("INVALID_PARAMETER", "%s is required (1..200 characters)", name)
	}
	for _, r := range id {
		if r < 0x20 || r == 0x7f {
			return nil, toolErr("INVALID_PARAMETER", "%s contains control characters", name)
		}
	}
	return map[string]string{"stage_id": id}, nil
}

type AuthBeginIn struct {
	InstanceID string  `json:"instance_id,omitempty" jsonschema:"configured instance id"`
	ChannelID  string  `json:"channel_id" jsonschema:"channel that implements the staged authorization"`
	GroupID    *uint64 `json:"group_id,omitempty" jsonschema:"attach the authorization to an existing group"`
	Proxy      any     `json:"proxy,omitempty" jsonschema:"proxy config used for the authorization flow; destination policy applies"`
}

func (a *API) authBegin(ctx context.Context, in AuthBeginIn) (Envelope, error) {
	if err := requireNonEmpty("channel_id", in.ChannelID); err != nil {
		return Envelope{}, err
	}
	body := map[string]any{"channel_id": in.ChannelID}
	if in.GroupID != nil {
		if *in.GroupID == 0 {
			return Envelope{}, toolErr("INVALID_PARAMETER", "group_id must be positive when supplied")
		}
		body["group_id"] = *in.GroupID
	}
	if in.Proxy != nil {
		if in.GroupID != nil {
			return Envelope{}, toolErr("INVALID_PARAMETER", "rc.67 rejects proxy together with group_id")
		}
		var proxy struct {
			URL string `json:"url"`
		}
		_ = json.Unmarshal(mustJSON(in.Proxy), &proxy)
		if proxy.URL != "" {
			if err := a.Policy.CheckTarget(proxy.URL); err != nil {
				return Envelope{}, err
			}
		}
		body["proxy"] = in.Proxy
	}
	env, err := a.invokeEnvelope(ctx, in.InstanceID, "control.credential-stages.authorize", nil, body, "")
	if err != nil {
		return Envelope{}, err
	}
	// The upstream response carries secret response headers (device/OAuth
	// material). Keep the raw document in an operator artifact and return only
	// what the human needs to complete the flow.
	if a.Artifacts != nil {
		if meta, putErr := a.Artifacts.Put(artifacts.KindSecret, env.RawData(), artifacts.Meta{
			Operation: "control.credential-stages.authorize", Instance: env.InstanceID,
			Source: "staged authorization", ContentType: "application/json",
			Note: "authorization stage material",
		}); putErr == nil {
			env.Artifact = &meta
		}
	}
	var st Stage
	_ = json.Unmarshal(env.RawData(), &st)
	summary := map[string]any{
		"stage_id":         st.StageID,
		"status":           st.Status,
		"channel_id":       st.ChannelID,
		"expires_at_ms":    st.ExpiresAtMS,
		"poll_interval_ms": st.PollIntervalMS,
		"next_poll_at_ms":  st.NextPollAtMS,
		"verification_uri": st.VerificationUR,
		"user_code":        st.UserCode,
	}
	env.SetData(mustJSON(summary))
	env.Warnings = append(env.Warnings,
		"the user completes sign-in and consent at the provider; this server never accepts a password, 2FA code or browser cookie",
		"poll no earlier than next_poll_at_ms; oauth callback codes belong to the operator channel, not to chat")
	return *env, nil
}

type StageGetIn struct {
	InstanceID string `json:"instance_id,omitempty" jsonschema:"configured instance id"`
	StageID    string `json:"stage_id" jsonschema:"opaque stage id returned by gptload_auth_begin"`
}

func (a *API) stageGet(ctx context.Context, in StageGetIn) (Envelope, error) {
	p, err := stageIDParam("stage_id", in.StageID)
	if err != nil {
		return Envelope{}, err
	}
	env, err := a.read(ctx, in.InstanceID, "control.credential-stages.get", p, nil)
	if err != nil {
		return Envelope{}, err
	}
	return *env, nil
}

func (a *API) stageDevicePoll(ctx context.Context, in StageGetIn) (Envelope, error) {
	p, err := stageIDParam("stage_id", in.StageID)
	if err != nil {
		return Envelope{}, err
	}
	// Respect next_poll_at_ms: a polling storm is an upstream denial-of-service
	// vector, and rc.67 publishes the next legal poll time.
	current, gerr := a.read(ctx, in.InstanceID, "control.credential-stages.get", p, nil)
	if gerr == nil {
		var st Stage
		if json.Unmarshal(current.RawData(), &st) == nil && st.NextPollAtMS != nil {
			now := time.Now().UnixMilli()
			if now < *st.NextPollAtMS {
				return Envelope{}, &ToolError{Code: "POLL_TOO_EARLY",
					Message: "upstream asked to wait before the next device poll",
					Details: mustJSON(map[string]any{"next_poll_at_ms": *st.NextPollAtMS, "now_ms": now})}
			}
		}
	}
	body := map[string]any{}
	env, err := a.invokeEnvelope(ctx, in.InstanceID, "control.credential-stages.device-poll", p, body, "")
	if err != nil {
		return Envelope{}, err
	}
	env.Warnings = append(env.Warnings, "device polling contacts the provider; honour next_poll_at_ms and stage expiry")
	return *env, nil
}

type StageOAuthCompleteIn struct {
	InstanceID  string `json:"instance_id,omitempty" jsonschema:"configured instance id"`
	StageID     string `json:"stage_id" jsonschema:"opaque stage id"`
	CallbackURL string `json:"callback_url" jsonschema:"full callback URL including code and state; supplied by the operator, never invented"`
}

func (a *API) stageOAuthComplete(ctx context.Context, in StageOAuthCompleteIn) (Envelope, error) {
	p, err := stageIDParam("stage_id", in.StageID)
	if err != nil {
		return Envelope{}, err
	}
	if err := requireNonEmpty("callback_url", in.CallbackURL); err != nil {
		return Envelope{}, err
	}
	_, env, err := a.invokeWithPost(ctx, in.InstanceID, "control.credential-stages.oauth-callback", p, nil, map[string]any{"callback_url": in.CallbackURL}, "", func(env *Envelope) (string, string, error) {
		resultHash, artifactID := "", ""
		if a.Artifacts != nil {
			meta, putErr := a.Artifacts.Put(artifacts.KindSecret, env.RawData(), artifacts.Meta{
				Operation: "control.credential-stages.oauth-callback", Instance: env.InstanceID,
				Source: "oauth completion", ContentType: "application/json", Note: "oauth completion result",
			})
			if putErr != nil {
				return "", "", toolErr("ARTIFACT_WRITE_FAILED", "%s", putErr.Error())
			}
			env.Artifact = &meta
			resultHash, artifactID = meta.SHA256, meta.ID
		}
		env.SetData(mustJSON(map[string]any{"completed": true, "stage_id": in.StageID}))
		env.Warnings = append(env.Warnings,
			"the callback URL contains a one-time code and state; it is not echoed, stored in the journal or written to logs")
		if resultHash == "" {
			resultHash = hashBytes(env.RawData())
		}
		return resultHash, artifactID, nil
	})
	if err != nil {
		return Envelope{}, err
	}
	return *env, nil
}

func (a *API) stageCancel(ctx context.Context, in StageGetIn) (Envelope, error) {
	p, err := stageIDParam("stage_id", in.StageID)
	if err != nil {
		return Envelope{}, err
	}
	env, err := a.mutate(ctx, in.InstanceID, "control.credential-stages.cancel", p, nil, "", "", nil)
	if err != nil {
		return Envelope{}, err
	}
	return *env, nil
}

type StageImportIn struct {
	InstanceID string  `json:"instance_id,omitempty" jsonschema:"configured instance id"`
	ChannelID  string  `json:"channel_id" jsonschema:"channel that parses the credential file"`
	Content    string  `json:"content" jsonschema:"credential file content (text); not stored by this server"`
	FileName   string  `json:"file_name,omitempty" jsonschema:"file name shown to upstream, default credentials.txt"`
	GroupID    *uint64 `json:"group_id,omitempty" jsonschema:"attach to an existing group"`
	Proxy      any     `json:"proxy,omitempty" jsonschema:"proxy config; mutually exclusive with group_id"`
}

func (a *API) stageImport(ctx context.Context, in StageImportIn) (Envelope, error) {
	if err := requireNonEmpty("channel_id", in.ChannelID); err != nil {
		return Envelope{}, err
	}
	if strings.TrimSpace(in.Content) == "" {
		return Envelope{}, toolErr("INVALID_PARAMETER", "content is required")
	}
	if len(in.Content) > 1<<20 {
		return Envelope{}, toolErr("LIMIT_EXCEEDED", "credential import content is limited to 1 MiB")
	}
	fields := map[string]string{"channel_id": in.ChannelID}
	if in.GroupID != nil {
		fields["group_id"] = strconv.FormatUint(*in.GroupID, 10)
		if in.Proxy != nil {
			return Envelope{}, toolErr("INVALID_PARAMETER", "rc.67 rejects proxy together with group_id")
		}
	}
	if in.Proxy != nil {
		var proxy struct {
			URL string `json:"url"`
		}
		_ = json.Unmarshal(mustJSON(in.Proxy), &proxy)
		if proxy.URL != "" {
			if err := a.Policy.CheckTarget(proxy.URL); err != nil {
				return Envelope{}, err
			}
		}
		fields["proxy"] = string(mustJSON(in.Proxy))
	}
	name := in.FileName
	if name == "" {
		name = "credentials.txt"
	}
	env, err := a.invokeMultipart(ctx, in.InstanceID, "control.credential-stages.import", &client.Multipart{
		Fields: fields,
		Files:  []client.FilePart{{Field: "file", Name: name, Bytes: []byte(in.Content)}},
	})
	if err != nil {
		return Envelope{}, err
	}
	env.Warnings = append(env.Warnings, "the file content is sent to GPT Load and not retained here")
	return *env, nil
}

type StageImportBatchIn struct {
	InstanceID  string      `json:"instance_id,omitempty" jsonschema:"configured instance id"`
	ChannelID   string      `json:"channel_id" jsonschema:"channel that parses the files"`
	Files       []StageFile `json:"files" jsonschema:"one entry per credential file, bounded by limits.max_batch"`
	PreparedIDs []string    `json:"prepared_import_ids,omitempty" jsonschema:"optional prepared import ids from a previous preview"`
	GroupID     *uint64     `json:"group_id,omitempty"`
	Proxy       any         `json:"proxy,omitempty"`
}

type StageFile struct {
	Name    string `json:"name,omitempty" jsonschema:"file name"`
	Content string `json:"content" jsonschema:"file content"`
}

func (a *API) stageImportBatch(ctx context.Context, in StageImportBatchIn) (Envelope, error) {
	if err := requireNonEmpty("channel_id", in.ChannelID); err != nil {
		return Envelope{}, err
	}
	if len(in.Files) == 0 {
		return Envelope{}, toolErr("INVALID_PARAMETER", "files is required")
	}
	if len(in.Files) > a.Config.Limits.MaxBatch {
		return Envelope{}, toolErr("LIMIT_EXCEEDED", "at most %d files per batch", a.Config.Limits.MaxBatch)
	}
	fields := map[string]string{"channel_id": in.ChannelID}
	if in.GroupID != nil {
		fields["group_id"] = strconv.FormatUint(*in.GroupID, 10)
	}
	if in.Proxy != nil {
		fields["proxy"] = string(mustJSON(in.Proxy))
	}
	if len(in.PreparedIDs) > 0 {
		fields["prepared_import_ids"] = string(mustJSON(in.PreparedIDs))
	}
	var parts []client.FilePart
	total := 0
	for i, f := range in.Files {
		total += len(f.Content)
		if total > 4<<20 {
			return Envelope{}, toolErr("LIMIT_EXCEEDED", "batch upload is limited to 4 MiB")
		}
		name := f.Name
		if name == "" {
			name = "credentials-" + strconv.Itoa(i+1) + ".txt"
		}
		parts = append(parts, client.FilePart{Field: "file", Name: name, Bytes: []byte(f.Content)})
	}
	env, err := a.invokeMultipart(ctx, in.InstanceID, "control.credential-stages.import-batch", &client.Multipart{Fields: fields, Files: parts})
	if err != nil {
		return Envelope{}, err
	}
	env.Warnings = append(env.Warnings, "batch stage import is all-or-error upstream: read data for per-file results")
	return *env, nil
}

func RegisterStages(s *mcp.Server, a *API) []string {
	add(s, &mcp.Tool{
		Name: "gptload_auth_begin", Title: "Begin staged authorization",
		Description: "Start the official GPT Load OAuth/device authorization for a channel. Returns stage_id, verification URL and user code; provider tokens never reach the model.",
		Annotations: mutating(false, false),
	}, a.authBegin)
	add(s, &mcp.Tool{
		Name: "gptload_stage_get", Title: "Get authorization stage",
		Description: "Read stage status, expiry and the next legal poll time (next_poll_at_ms).",
		Annotations: readOnly(),
	}, a.stageGet)
	add(s, &mcp.Tool{
		Name: "gptload_stage_device_poll", Title: "Poll device authorization",
		Description: "Poll a device authorization. Refused locally when next_poll_at_ms is in the future.",
		Annotations: probing(),
	}, a.stageDevicePoll)
	add(s, &mcp.Tool{
		Name: "gptload_stage_oauth_complete", Title: "Complete OAuth callback",
		Description: "Complete an OAuth stage with the operator-supplied callback URL. The URL is treated as a secret and never echoed.",
		Annotations: mutating(false, false),
	}, a.stageOAuthComplete)
	add(s, &mcp.Tool{
		Name: "gptload_stage_cancel", Title: "Cancel authorization stage",
		Description: "Cancel a pending credential stage.",
		Annotations: mutating(false, false),
	}, a.stageCancel)
	add(s, &mcp.Tool{
		Name: "gptload_stage_import", Title: "Import a credential file into a stage",
		Description: "Upload one credential file to the staged import route (multipart, as rc.67 requires).",
		Annotations: mutating(false, false),
	}, a.stageImport)
	add(s, &mcp.Tool{
		Name: "gptload_stage_import_batch", Title: "Import credential files in batch",
		Description: "Upload several credential files to the staged batch import route, bounded by limits.max_batch.",
		Annotations: mutating(false, false),
	}, a.stageImportBatch)
	return []string{
		"gptload_auth_begin", "gptload_stage_get", "gptload_stage_device_poll",
		"gptload_stage_oauth_complete", "gptload_stage_cancel", "gptload_stage_import",
		"gptload_stage_import_batch",
	}
}

var _ = url.Values{}
