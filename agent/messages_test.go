package agent

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"
)

func TestMessageJSONOmitsUnsetFields(t *testing.T) {
	var msgs Messages
	if err := msgs.AppendUser("hi"); err != nil {
		t.Fatalf("AppendUser: %v", err)
	}
	msgs.AppendAssistant("", ToolCall{ID: "c1", Name: "echo", Emoji: "📣", Input: json.RawMessage(`{"text":"hi"}`)})
	msgs.AppendTool(ToolResult{ToolCallID: "c1", ToolName: "echo", Output: "hi"})
	for i := range msgs {
		msgs[i].Time = time.Time{}
	}

	got, err := json.Marshal(msgs)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	want := `[{"role":"user","content":[{"type":"text","text":"hi"}]},` +
		`{"role":"assistant","content":[{"type":"tool-call","tool_call_id":"c1","tool_name":"echo","tool_emoji":"📣","tool_input":{"text":"hi"}}]},` +
		`{"role":"tool","content":[{"type":"tool-result","tool_call_id":"c1","tool_name":"echo","tool_output":"hi"}]}]`
	if string(got) != want {
		t.Fatalf("JSON = %s\nwant   %s", got, want)
	}

	var back Messages
	if err := json.Unmarshal(got, &back); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if !reflect.DeepEqual(back, msgs) {
		t.Fatalf("round trip = %+v, want %+v", back, msgs)
	}
}

func TestMessageJSONReadsLegacyFieldNames(t *testing.T) {
	legacy := `[{"Role":"user","Content":[{"Type":"text","Text":"hi","URL":"","ToolCallID":"","ToolName":"","ToolInput":null,"ToolOutput":"","MediaType":"","Filename":"","ProviderOptions":null}],"ProviderOptions":null},` +
		`{"Role":"assistant","Content":[{"Type":"tool-call","Text":"","ToolCallID":"c1","ToolName":"echo","ToolInput":{"text":"hi"},"ProviderOptions":{"k":"v"}}]},` +
		`{"Role":"tool","Content":[{"Type":"tool-result","ToolCallID":"c1","ToolName":"echo","ToolOutput":"hi"}]},` +
		`{"Role":"user","Content":[{"Type":"file","URL":"data:audio/mpeg;base64,AA==","MediaType":"audio/mpeg","Filename":"a.mp3"}]}]`
	var got Messages
	if err := json.Unmarshal([]byte(legacy), &got); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	want := Messages{
		{Role: RoleUser, Content: []Part{{Type: PartText, Text: "hi"}}},
		{Role: RoleAssistant, Content: []Part{{
			Type: PartToolCall, ToolCallID: "c1", ToolName: "echo",
			ToolInput: json.RawMessage(`{"text":"hi"}`), ProviderOptions: map[string]any{"k": "v"},
		}}},
		{Role: RoleTool, Content: []Part{{Type: PartToolResult, ToolCallID: "c1", ToolName: "echo", ToolOutput: "hi"}}},
		{Role: RoleUser, Content: []Part{{Type: PartFile, URL: "data:audio/mpeg;base64,AA==", MediaType: "audio/mpeg", Filename: "a.mp3"}}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("legacy decode = %+v\nwant %+v", got, want)
	}
}

func TestOnlyUserTimeIsSent(t *testing.T) {
	var m Messages
	if err := m.AppendUser("hi"); err != nil {
		t.Fatal(err)
	}
	m[0].Time = time.Date(2026, 11, 21, 14, 3, 0, 0, time.FixedZone("", 8*3600))
	m.AppendAssistant("hello")
	m = append(m, Message{Role: RoleUser, Content: []Part{{Type: PartText, Text: "saved before times"}}})

	got := m.toProvider()
	if len(got[0].Content) != 2 || got[0].Content[0].Text != "[2026-11-21 14:03 Sat +08:00]" || got[0].Content[1].Text != "hi" {
		t.Fatalf("expected the user message prefixed with its time, got %+v", got[0].Content)
	}
	if m[1].Time.IsZero() || len(got[1].Content) != 1 {
		t.Fatalf("expected the assistant message to record its time without showing it, got %+v", got[1].Content)
	}
	if len(got[2].Content) != 1 {
		t.Fatalf("expected a message without time to be sent as is, got %+v", got[2].Content)
	}
}
