package services

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"
)

const (
	websiteAIEndpoint        = "https://api.openai.com/v1/responses"
	websiteAIMaxOutputTokens = 12000
	// Production nginx closes a proxied request after 60 seconds.
	websiteAITimeout         = 55 * time.Second
	websiteAIMaxInstructions = 80_000
	websiteAIMaxInput        = 200_000
	websiteAIMaxImages       = 2
	websiteAIMaxImageBytes   = 3 << 20
	websiteAIMaxSchemaBytes  = 40_000
)

var (
	ErrWebsiteAINotConfigured = errors.New("AI website generation is not configured on this server")
	//lint:ignore ST1005 Shown to people in the website editor.
	ErrWebsiteAIIncomplete = errors.New("The AI answer was too long to finish. Ask for a smaller change")
	//lint:ignore ST1005 Shown to people in the website editor.
	ErrWebsiteAIRefused = errors.New("The AI could not help with this request. Try describing it differently")
	//lint:ignore ST1005 Shown to people in the website editor.
	ErrWebsiteAIBusy = errors.New("The AI service is busy. Try again in a moment")

	//lint:ignore ST1005 Shown to people in the website editor.
	ErrWebsiteAINoCredit = errors.New("The OpenAI account has no credit left. Add credit, then try again")

	websiteAISchemaName = regexp.MustCompile(`^[a-z0-9_]{1,64}$`)
	websiteAIImage      = regexp.MustCompile(`^data:image/(?:png|jpeg|webp);base64,[A-Za-z0-9+/]+={0,2}$`)
)

// WebsiteAIRequest never carries a model, token limit or endpoint: those stay
// server-owned so a project administrator cannot raise the cost of a request.
type WebsiteAIRequest struct {
	Instructions string          `json:"instructions"`
	Input        string          `json:"input"`
	Images       []string        `json:"images,omitempty"`
	SchemaName   string          `json:"schemaName,omitempty"`
	Schema       json.RawMessage `json:"schema,omitempty"`
}

func (r WebsiteAIRequest) Validate() error {
	if strings.TrimSpace(r.Instructions) == "" || len(r.Instructions) > websiteAIMaxInstructions {
		return fmt.Errorf("AI instructions are missing or too long")
	}
	if strings.TrimSpace(r.Input) == "" || len(r.Input) > websiteAIMaxInput {
		return fmt.Errorf("AI input is missing or too long")
	}
	if len(r.Images) > websiteAIMaxImages {
		//lint:ignore ST1005 Shown to people in the website editor.
		return fmt.Errorf("Use at most %d reference images", websiteAIMaxImages)
	}
	for _, image := range r.Images {
		if len(image) > websiteAIMaxImageBytes || !websiteAIImage.MatchString(image) {
			//lint:ignore ST1005 Shown to people in the website editor.
			return fmt.Errorf("Reference images must be PNG, JPEG or WebP and under 2 MB")
		}
	}
	if len(r.Schema) == 0 {
		return nil
	}
	var schema map[string]interface{}
	if len(r.Schema) > websiteAIMaxSchemaBytes || json.Unmarshal(r.Schema, &schema) != nil || schema == nil || !websiteAISchemaName.MatchString(r.SchemaName) {
		return fmt.Errorf("AI response schema is invalid")
	}
	return nil
}

func websiteAIPayload(model string, request WebsiteAIRequest) map[string]interface{} {
	text := request.Input
	if len(request.Schema) == 0 {
		// OpenAI rejects JSON mode unless the input itself, not only the instructions, asks for JSON.
		text += "\n\nAnswer with one JSON object."
	}
	content := []map[string]interface{}{{"type": "input_text", "text": text}}
	for _, image := range request.Images {
		content = append(content, map[string]interface{}{"type": "input_image", "image_url": image})
	}
	format := map[string]interface{}{"type": "json_object"}
	if len(request.Schema) > 0 {
		format = map[string]interface{}{"type": "json_schema", "name": request.SchemaName, "strict": true, "schema": request.Schema}
	}
	return map[string]interface{}{
		"model":             model,
		"instructions":      request.Instructions,
		"input":             []map[string]interface{}{{"role": "user", "content": content}},
		"max_output_tokens": websiteAIMaxOutputTokens,
		"store":             false,
		"text":              map[string]interface{}{"format": format},
	}
}

// decodeWebsiteAI returns only a complete JSON object produced by the model.
func decodeWebsiteAI(body []byte) (json.RawMessage, error) {
	var response struct {
		Status string `json:"status"`
		Output []struct {
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"output"`
	}
	if err := json.Unmarshal(body, &response); err != nil {
		return nil, err
	}
	if response.Status == "incomplete" {
		return nil, ErrWebsiteAIIncomplete
	}
	for _, output := range response.Output {
		for _, content := range output.Content {
			if content.Type == "refusal" {
				return nil, ErrWebsiteAIRefused
			}
			if content.Type != "output_text" {
				continue
			}
			var object map[string]json.RawMessage
			if err := json.Unmarshal([]byte(content.Text), &object); err != nil || object == nil {
				return nil, fmt.Errorf("AI response was not a JSON object")
			}
			return json.RawMessage(content.Text), nil
		}
	}
	return nil, fmt.Errorf("AI response did not contain output_text")
}

func GenerateWebsiteContent(ctx context.Context, request WebsiteAIRequest) (json.RawMessage, error) {
	return generateWebsiteContent(ctx, &http.Client{Timeout: websiteAITimeout}, websiteAIEndpoint, request)
}

func generateWebsiteContent(ctx context.Context, client *http.Client, endpoint string, request WebsiteAIRequest) (json.RawMessage, error) {
	apiKey := strings.TrimSpace(os.Getenv("OPENAI_API_KEY"))
	model := strings.TrimSpace(os.Getenv("OPENAI_WEBSITE_MODEL"))
	if model == "" {
		model = strings.TrimSpace(os.Getenv("OPENAI_TRANSLATION_MODEL"))
	}
	if apiKey == "" || model == "" {
		return nil, ErrWebsiteAINotConfigured
	}
	body, err := json.Marshal(websiteAIPayload(model, request))
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("Content-Type", "application/json")
	response, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	responseBody, err := io.ReadAll(io.LimitReader(response.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if bytes.Contains(responseBody, []byte(`"insufficient_quota"`)) && response.StatusCode == http.StatusTooManyRequests {
		return nil, ErrWebsiteAINoCredit
	}
	if response.StatusCode == http.StatusTooManyRequests || response.StatusCode == http.StatusServiceUnavailable {
		return nil, ErrWebsiteAIBusy
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, fmt.Errorf("OpenAI returned status %d", response.StatusCode)
	}
	return decodeWebsiteAI(responseBody)
}
