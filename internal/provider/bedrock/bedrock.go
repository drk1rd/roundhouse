// Package bedrock talks to Amazon Bedrock through the Converse and
// ConverseStream APIs, which serve Claude, Llama, Mistral, Nova and other
// models with one request shape. Requests are signed with SigV4 by the AWS
// SDK; credentials come from the IAM role, the environment, a profile or
// static keys.
//
// The adapter maps Converse to and from the Anthropic Messages format, so
// /v1/messages maps directly, and OpenAI clients go through the same
// (tested) Anthropic <-> OpenAI translators as the anthropic provider.
package bedrock

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime/document"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime/types"
	"github.com/aws/smithy-go"
	"github.com/aws/smithy-go/middleware"
	"github.com/tidwall/gjson"

	"github.com/drk1rd/roundhouse/internal/config"
	"github.com/drk1rd/roundhouse/internal/keys"
	"github.com/drk1rd/roundhouse/internal/provider"
	"github.com/drk1rd/roundhouse/internal/translate"
)

// Client is one Bedrock region and set of AWS credentials.
type Client struct {
	name      string
	rt        *bedrockruntime.Client
	pool      *keys.Pool
	maxTokens int
}

// New builds a client. Credentials are resolved lazily, on first use.
func New(ctx context.Context, name string, p config.Provider, pool *keys.Pool) (*Client, error) {
	opts := []func(*awsconfig.LoadOptions) error{
		awsconfig.WithRegion(p.Region),
		awsconfig.WithHTTPClient(provider.NewHTTPClient(p.Timeouts.Connect.D())),
		// No SDK retries: Roundhouse's own failover decides what to do next.
		awsconfig.WithRetryMaxAttempts(1),
	}
	switch p.Auth.Mode {
	case "profile":
		opts = append(opts, awsconfig.WithSharedConfigProfile(p.Auth.Profile))
	case "static":
		opts = append(opts, awsconfig.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(
			p.Auth.AccessKeyID.Reveal(), p.Auth.SecretAccessKey.Reveal(), p.Auth.SessionToken.Reveal())))
	}
	// iam_role and env use the SDK's default chain: environment variables,
	// web identity, ECS task role or EC2 instance role.
	cfg, err := awsconfig.LoadDefaultConfig(ctx, opts...)
	if err != nil {
		return nil, err
	}
	rt := bedrockruntime.NewFromConfig(cfg, func(o *bedrockruntime.Options) {
		if p.BaseURL != "" {
			o.BaseEndpoint = aws.String(p.BaseURL) // VPC endpoint, or a test server
		}
	})
	return &Client{name: name, rt: rt, pool: pool, maxTokens: p.MaxTokens}, nil
}

func (c *Client) Name() string     { return c.name }
func (c *Client) Keys() *keys.Pool { return c.pool }

// Chat serves an OpenAI chat request.
func (c *Client) Chat(ctx context.Context, body []byte, stream bool, _ int) (*provider.Response, error) {
	mb, err := translate.ChatToMessages(body, c.maxTokens)
	if err != nil {
		return nil, badRequest(err)
	}
	return c.converse(ctx, mb, stream, true)
}

// Messages serves an Anthropic-format request (router.MessagesNative).
func (c *Client) Messages(ctx context.Context, body []byte, stream bool, _ int) (*provider.Response, error) {
	return c.converse(ctx, body, stream, false)
}

func (c *Client) converse(ctx context.Context, anthropicBody []byte, stream, toOpenAI bool) (*provider.Response, error) {
	req, err := fromAnthropic(anthropicBody)
	if err != nil {
		return nil, badRequest(err)
	}
	model := aws.ToString(req.ModelId)
	if !stream {
		out, err := c.rt.Converse(ctx, req)
		if err != nil {
			return nil, classify(ctx, err)
		}
		b, err := toAnthropic(out, model)
		if err != nil {
			return nil, err
		}
		if toOpenAI {
			if b, err = translate.MessagesResponseToChat(b); err != nil {
				return nil, err
			}
		}
		return &provider.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(b))}, nil
	}
	out, err := c.rt.ConverseStream(ctx, streamInput(req))
	if err != nil {
		return nil, classify(ctx, err)
	}
	es := out.GetStream()
	var events provider.EventStream = &streamEvents{ctx: ctx, es: es, model: model, id: requestID(out.ResultMetadata)}
	if toOpenAI {
		events = translate.MessagesStreamToChat(events)
	}
	return &provider.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: closer{es}, Events: events}, nil
}

// streamInput copies the shared fields; the two input types are identical
// in shape.
func streamInput(in *bedrockruntime.ConverseInput) *bedrockruntime.ConverseStreamInput {
	return &bedrockruntime.ConverseStreamInput{
		ModelId: in.ModelId, Messages: in.Messages, System: in.System,
		InferenceConfig: in.InferenceConfig, ToolConfig: in.ToolConfig,
	}
}

type closer struct {
	es *bedrockruntime.ConverseStreamEventStream
}

func (c closer) Read([]byte) (int, error) { return 0, io.EOF }
func (c closer) Close() error             { return c.es.Close() }

func requestID(md middleware.Metadata) string {
	if id, ok := awsmiddlewareRequestID(md); ok {
		return id
	}
	return "bedrock"
}

func badRequest(err error) *provider.Error {
	return &provider.Error{Class: provider.ClassBadRequest, Status: http.StatusBadRequest, Message: err.Error()}
}

// --- Anthropic request -> Converse -------------------------------------------

func fromAnthropic(body []byte) (*bedrockruntime.ConverseInput, error) {
	in := gjson.ParseBytes(body)
	req := &bedrockruntime.ConverseInput{ModelId: aws.String(in.Get("model").Str)}

	if s := in.Get("system"); s.Exists() {
		text := s.Str
		if s.IsArray() {
			var parts []string
			s.ForEach(func(_, b gjson.Result) bool { parts = append(parts, b.Get("text").Str); return true })
			text = strings.Join(parts, "\n")
		}
		if text != "" {
			req.System = []types.SystemContentBlock{&types.SystemContentBlockMemberText{Value: text}}
		}
	}

	var err error
	in.Get("messages").ForEach(func(_, m gjson.Result) bool {
		var blocks []types.ContentBlock
		c := m.Get("content")
		if c.Type == gjson.String {
			blocks = append(blocks, &types.ContentBlockMemberText{Value: c.Str})
		} else {
			c.ForEach(func(_, b gjson.Result) bool {
				var blk types.ContentBlock
				blk, err = contentBlock(b)
				if blk != nil {
					blocks = append(blocks, blk)
				}
				return err == nil
			})
		}
		if len(blocks) > 0 {
			req.Messages = append(req.Messages, types.Message{Role: types.ConversationRole(m.Get("role").Str), Content: blocks})
		}
		return err == nil
	})
	if err != nil {
		return nil, err
	}

	ic := &types.InferenceConfiguration{}
	if v := in.Get("max_tokens"); v.Exists() {
		ic.MaxTokens = aws.Int32(int32(v.Int())) //nolint:gosec // token limits fit
	}
	if v := in.Get("temperature"); v.Exists() {
		ic.Temperature = aws.Float32(float32(v.Float()))
	}
	if v := in.Get("top_p"); v.Exists() {
		ic.TopP = aws.Float32(float32(v.Float()))
	}
	in.Get("stop_sequences").ForEach(func(_, v gjson.Result) bool {
		ic.StopSequences = append(ic.StopSequences, v.Str)
		return true
	})
	req.InferenceConfig = ic

	if tools := in.Get("tools"); tools.IsArray() && len(tools.Array()) > 0 {
		tc := &types.ToolConfiguration{}
		tools.ForEach(func(_, t gjson.Result) bool {
			if typ := t.Get("type").Str; typ != "" && typ != "custom" {
				err = errors.New("server tool " + typ + " is not supported on Bedrock")
				return false
			}
			var schema any = map[string]any{"type": "object"}
			if s := t.Get("input_schema"); s.IsObject() {
				_ = json.Unmarshal([]byte(s.Raw), &schema)
			}
			spec := types.ToolSpecification{Name: aws.String(t.Get("name").Str),
				InputSchema: &types.ToolInputSchemaMemberJson{Value: document.NewLazyDocument(schema)}}
			if d := t.Get("description").Str; d != "" {
				spec.Description = aws.String(d)
			}
			tc.Tools = append(tc.Tools, &types.ToolMemberToolSpec{Value: spec})
			return true
		})
		if err != nil {
			return nil, err
		}
		switch ch := in.Get("tool_choice"); ch.Get("type").Str {
		case "any":
			tc.ToolChoice = &types.ToolChoiceMemberAny{Value: types.AnyToolChoice{}}
		case "tool":
			tc.ToolChoice = &types.ToolChoiceMemberTool{Value: types.SpecificToolChoice{Name: aws.String(ch.Get("name").Str)}}
		case "auto":
			tc.ToolChoice = &types.ToolChoiceMemberAuto{Value: types.AutoToolChoice{}}
		}
		req.ToolConfig = tc
	}
	return req, nil
}

func contentBlock(b gjson.Result) (types.ContentBlock, error) {
	switch typ := b.Get("type").Str; typ {
	case "text":
		return &types.ContentBlockMemberText{Value: b.Get("text").Str}, nil
	case "image":
		data, mt, err := base64Source(b.Get("source"))
		if err != nil {
			return nil, err
		}
		return &types.ContentBlockMemberImage{Value: types.ImageBlock{
			Format: types.ImageFormat(strings.TrimPrefix(mt, "image/")), Source: &types.ImageSourceMemberBytes{Value: data}}}, nil
	case "document":
		data, _, err := base64Source(b.Get("source"))
		if err != nil {
			return nil, err
		}
		return &types.ContentBlockMemberDocument{Value: types.DocumentBlock{
			Format: types.DocumentFormatPdf, Name: aws.String("document"), Source: &types.DocumentSourceMemberBytes{Value: data}}}, nil
	case "tool_use":
		var input any = map[string]any{}
		if r := b.Get("input"); r.IsObject() {
			_ = json.Unmarshal([]byte(r.Raw), &input)
		}
		return &types.ContentBlockMemberToolUse{Value: types.ToolUseBlock{
			ToolUseId: aws.String(b.Get("id").Str), Name: aws.String(b.Get("name").Str), Input: document.NewLazyDocument(input)}}, nil
	case "tool_result":
		text := b.Get("content").Str
		if c := b.Get("content"); c.IsArray() {
			var parts []string
			c.ForEach(func(_, x gjson.Result) bool { parts = append(parts, x.Get("text").Str); return true })
			text = strings.Join(parts, "\n")
		}
		res := types.ToolResultBlock{ToolUseId: aws.String(b.Get("tool_use_id").Str),
			Content: []types.ToolResultContentBlock{&types.ToolResultContentBlockMemberText{Value: text}}}
		if b.Get("is_error").Bool() {
			res.Status = types.ToolResultStatusError
		}
		return &types.ContentBlockMemberToolResult{Value: res}, nil
	case "thinking", "redacted_thinking":
		return nil, nil // not carried over
	default:
		return nil, errors.New("content block type " + typ + " is not supported on Bedrock")
	}
}

func base64Source(s gjson.Result) ([]byte, string, error) {
	if s.Get("type").Str != "base64" {
		return nil, "", errors.New("bedrock needs images and documents inline (base64), not by URL")
	}
	data, err := base64.StdEncoding.DecodeString(s.Get("data").Str)
	if err != nil {
		return nil, "", errors.New("invalid base64 media data")
	}
	return data, s.Get("media_type").Str, nil
}

// --- Converse -> Anthropic -----------------------------------------------------

var stopReasons = map[types.StopReason]string{
	types.StopReasonEndTurn: "end_turn", types.StopReasonToolUse: "tool_use",
	types.StopReasonMaxTokens: "max_tokens", types.StopReasonStopSequence: "stop_sequence",
	types.StopReasonGuardrailIntervened: "refusal", types.StopReasonContentFiltered: "refusal",
}

func stopReason(r types.StopReason) string {
	if s, ok := stopReasons[r]; ok {
		return s
	}
	return "end_turn"
}

func toAnthropic(out *bedrockruntime.ConverseOutput, model string) ([]byte, error) {
	content := []any{}
	if m, ok := out.Output.(*types.ConverseOutputMemberMessage); ok {
		for _, b := range m.Value.Content {
			switch v := b.(type) {
			case *types.ContentBlockMemberText:
				content = append(content, map[string]any{"type": "text", "text": v.Value})
			case *types.ContentBlockMemberToolUse:
				input := json.RawMessage(`{}`)
				if v.Value.Input != nil {
					if raw, err := v.Value.Input.MarshalSmithyDocument(); err == nil {
						input = raw
					}
				}
				content = append(content, map[string]any{"type": "tool_use", "id": aws.ToString(v.Value.ToolUseId),
					"name": aws.ToString(v.Value.Name), "input": input})
			}
		}
	}
	return json.Marshal(map[string]any{
		"id": "msg_" + requestID(out.ResultMetadata), "type": "message", "role": "assistant", "model": model,
		"content": content, "stop_reason": stopReason(out.StopReason), "stop_sequence": nil,
		"usage": usageJSON(out.Usage),
	})
}

func usageJSON(u *types.TokenUsage) map[string]any {
	if u == nil {
		return map[string]any{"input_tokens": 0, "output_tokens": 0}
	}
	return map[string]any{
		"input_tokens": aws.ToInt32(u.InputTokens), "output_tokens": aws.ToInt32(u.OutputTokens),
		"cache_read_input_tokens": aws.ToInt32(u.CacheReadInputTokens), "cache_creation_input_tokens": aws.ToInt32(u.CacheWriteInputTokens),
	}
}

// --- errors --------------------------------------------------------------------

// classify turns an SDK error into a provider.Error, keeping context errors
// as they are so timeouts and cancellations are recognised upstream.
func classify(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return err
	}
	status := 0
	var re *awshttp.ResponseError
	if errors.As(err, &re) {
		status = re.HTTPStatusCode()
	}
	code, msg := "", err.Error()
	var ae smithy.APIError
	if errors.As(err, &ae) {
		code, msg = ae.ErrorCode(), ae.ErrorMessage()
	}
	if status == 0 {
		status = statusForCode(code)
	}
	if status == 0 {
		return err // a network error: let the caller classify it
	}
	class := provider.Classify(status, code, msg)
	if status == http.StatusForbidden && !strings.Contains(strings.ToLower(msg), "security token") &&
		!strings.Contains(strings.ToLower(msg), "signature") {
		// "You don't have access to the model": the model, not the
		// credentials, is the problem; try the next target.
		class = provider.ClassUpstream5xx
	}
	return &provider.Error{Class: class, Status: status, Code: code, Message: msg}
}

// statusForCode covers exceptions raised inside an event stream, which
// carry no HTTP status.
func statusForCode(code string) int {
	switch strings.ToLower(strings.TrimSuffix(code, "Exception")) {
	case "throttling", "servicequotaexceeded", "modelnotready":
		return http.StatusTooManyRequests
	case "validation":
		return http.StatusBadRequest
	case "accessdenied":
		return http.StatusForbidden
	case "resourcenotfound":
		return http.StatusNotFound
	case "modeltimeout":
		return http.StatusGatewayTimeout
	case "serviceunavailable":
		return http.StatusServiceUnavailable
	case "internalserver", "modelstreamerror", "modelerror":
		return http.StatusBadGateway
	}
	return 0
}
