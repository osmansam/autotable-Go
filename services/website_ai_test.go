package services

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestWebsiteAIRequestValidation(t *testing.T) {
	valid := WebsiteAIRequest{Instructions: "Design", Input: "A bakery"}
	if err := valid.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*WebsiteAIRequest){
		"empty input":        func(r *WebsiteAIRequest) { r.Input = " " },
		"long input":         func(r *WebsiteAIRequest) { r.Input = strings.Repeat("x", websiteAIMaxInput+1) },
		"empty instructions": func(r *WebsiteAIRequest) { r.Instructions = "" },
		"remote image":       func(r *WebsiteAIRequest) { r.Images = []string{"https://internal.example/a.png"} },
		"svg image":          func(r *WebsiteAIRequest) { r.Images = []string{"data:image/svg+xml;base64,AAAA"} },
		"many images":        func(r *WebsiteAIRequest) { r.Images = make([]string, 3) },
		"unnamed schema":     func(r *WebsiteAIRequest) { r.Schema = json.RawMessage(`{"type":"object"}`) },
		"array schema":       func(r *WebsiteAIRequest) { r.SchemaName = "page"; r.Schema = json.RawMessage(`[]`) },
	} {
		request := valid
		change(&request)
		if request.Validate() == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

func TestGenerateWebsiteContentUsesServerOwnedModelAndSchema(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "test-key")
	t.Setenv("OPENAI_WEBSITE_MODEL", "")
	t.Setenv("OPENAI_TRANSLATION_MODEL", "fallback-model")
	var sent map[string]interface{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-key" {
			t.Errorf("authorization header missing")
		}
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &sent)
		_, _ = w.Write([]byte(`{"status":"completed","output":[{"content":[{"type":"output_text","text":"{\"title\":\"Fırın\"}"}]}]}`))
	}))
	defer server.Close()
	result, err := generateWebsiteContent(context.Background(), server.Client(), server.URL, WebsiteAIRequest{
		Instructions: "Design", Input: "A bakery", Images: []string{"data:image/png;base64,AAAA"},
		SchemaName: "page", Schema: json.RawMessage(`{"type":"object"}`),
	})
	if err != nil || string(result) != `{"title":"Fırın"}` {
		t.Fatalf("result=%s err=%v", result, err)
	}
	if sent["model"] != "fallback-model" || sent["store"] != false || sent["max_output_tokens"] != float64(websiteAIMaxOutputTokens) {
		t.Fatalf("payload=%v", sent)
	}
	format := sent["text"].(map[string]interface{})["format"].(map[string]interface{})
	if format["type"] != "json_schema" || format["strict"] != true {
		t.Fatalf("format=%v", format)
	}
}

func TestWebsiteAIJSONModeAsksForJSONInTheInput(t *testing.T) {
	input := func(request WebsiteAIRequest) string {
		message := websiteAIPayload("model", request)["input"].([]map[string]interface{})[0]
		return message["content"].([]map[string]interface{})[0]["text"].(string)
	}
	if got := input(WebsiteAIRequest{Input: "A bakery"}); !strings.HasPrefix(got, "A bakery") || !strings.Contains(got, "JSON") {
		t.Fatalf("input=%q", got)
	}
	if got := input(WebsiteAIRequest{Input: "A bakery", SchemaName: "page", Schema: json.RawMessage(`{}`)}); got != "A bakery" {
		t.Fatalf("schema input=%q", got)
	}
}

func TestGenerateWebsiteContentReportsFailuresWithoutProviderDetails(t *testing.T) {
	t.Setenv("OPENAI_WEBSITE_MODEL", "model")
	t.Setenv("OPENAI_API_KEY", "")
	request := WebsiteAIRequest{Instructions: "Design", Input: "A bakery"}
	if _, err := GenerateWebsiteContent(context.Background(), request); !errors.Is(err, ErrWebsiteAINotConfigured) {
		t.Fatalf("missing key error=%v", err)
	}
	t.Setenv("OPENAI_API_KEY", "test-key")
	for _, test := range []struct {
		status int
		body   string
		want   error
	}{
		{429, `{}`, ErrWebsiteAIBusy},
		{429, `{"error":{"code":"insufficient_quota"}}`, ErrWebsiteAINoCredit},
		{200, `{"status":"incomplete","output":[]}`, ErrWebsiteAIIncomplete},
		{200, `{"output":[{"content":[{"type":"refusal"}]}]}`, ErrWebsiteAIRefused},
		{200, `{"output":[{"content":[{"type":"output_text","text":"[1]"}]}]}`, nil},
		{500, `{"error":"secret detail"}`, nil},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(test.status)
			_, _ = w.Write([]byte(test.body))
		}))
		_, err := generateWebsiteContent(context.Background(), server.Client(), server.URL, request)
		server.Close()
		if err == nil || (test.want != nil && !errors.Is(err, test.want)) || strings.Contains(err.Error(), "secret") {
			t.Errorf("status %d body %s: %v", test.status, test.body, err)
		}
	}
}
