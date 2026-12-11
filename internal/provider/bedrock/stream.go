package bedrock

import (
	"context"
	"encoding/json"
	"io"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsmiddleware "github.com/aws/aws-sdk-go-v2/aws/middleware"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime/types"
	"github.com/aws/smithy-go/middleware"

	"github.com/drk1rd/roundhouse/internal/sse"
)

func awsmiddlewareRequestID(md middleware.Metadata) (string, bool) {
	return awsmiddleware.GetRequestIDMetadata(md)
}

// streamEvents turns ConverseStream events into Anthropic Messages events.
// Converse reports usage in a metadata event after messageStop, so the
// final message_delta is held until then.
type streamEvents struct {
	ctx     context.Context
	es      *bedrockruntime.ConverseStreamEventStream
	model   string
	id      string
	q       []*sse.Event
	started map[int32]bool
	stop    string
	done    bool
}

func (s *streamEvents) emit(typ string, v map[string]any) {
	v["type"] = typ
	b, _ := json.Marshal(v)
	s.q = append(s.q, &sse.Event{Event: typ, Data: b, HasData: true})
}

func (s *streamEvents) Next() (*sse.Event, error) {
	if s.started == nil {
		s.started = map[int32]bool{}
	}
	for {
		if len(s.q) > 0 {
			e := s.q[0]
			s.q = s.q[1:]
			return e, nil
		}
		if s.done {
			return nil, io.EOF
		}
		ev, ok := <-s.es.Events()
		if !ok {
			if err := s.es.Err(); err != nil {
				return nil, classify(s.ctx, err)
			}
			if s.stop == "" {
				return nil, io.EOF // ended early: no stop reason
			}
			s.finish(nil)
			continue
		}
		switch v := ev.(type) {
		case *types.ConverseStreamOutputMemberMessageStart:
			s.emit("message_start", map[string]any{"message": map[string]any{
				"id": "msg_" + s.id, "type": "message", "role": "assistant", "model": s.model,
				"content": []any{}, "stop_reason": nil, "stop_sequence": nil,
				"usage": map[string]any{"input_tokens": 0, "output_tokens": 0},
			}})
		case *types.ConverseStreamOutputMemberContentBlockStart:
			i := aws.ToInt32(v.Value.ContentBlockIndex)
			if tu, ok := v.Value.Start.(*types.ContentBlockStartMemberToolUse); ok {
				s.started[i] = true
				s.emit("content_block_start", map[string]any{"index": i, "content_block": map[string]any{
					"type": "tool_use", "id": aws.ToString(tu.Value.ToolUseId), "name": aws.ToString(tu.Value.Name), "input": map[string]any{},
				}})
			}
		case *types.ConverseStreamOutputMemberContentBlockDelta:
			i := aws.ToInt32(v.Value.ContentBlockIndex)
			switch d := v.Value.Delta.(type) {
			case *types.ContentBlockDeltaMemberText:
				if !s.started[i] {
					s.started[i] = true
					s.emit("content_block_start", map[string]any{"index": i, "content_block": map[string]any{"type": "text", "text": ""}})
				}
				s.emit("content_block_delta", map[string]any{"index": i, "delta": map[string]any{"type": "text_delta", "text": d.Value}})
			case *types.ContentBlockDeltaMemberToolUse:
				s.emit("content_block_delta", map[string]any{"index": i, "delta": map[string]any{
					"type": "input_json_delta", "partial_json": aws.ToString(d.Value.Input)}})
			}
		case *types.ConverseStreamOutputMemberContentBlockStop:
			if i := aws.ToInt32(v.Value.ContentBlockIndex); s.started[i] {
				s.emit("content_block_stop", map[string]any{"index": i})
			}
		case *types.ConverseStreamOutputMemberMessageStop:
			s.stop = stopReason(v.Value.StopReason)
		case *types.ConverseStreamOutputMemberMetadata:
			s.finish(v.Value.Usage)
		}
	}
}

func (s *streamEvents) finish(u *types.TokenUsage) {
	stop := s.stop
	if stop == "" {
		stop = "end_turn"
	}
	s.emit("message_delta", map[string]any{"delta": map[string]any{"stop_reason": stop, "stop_sequence": nil}, "usage": usageJSON(u)})
	s.emit("message_stop", map[string]any{})
	s.done = true
}
