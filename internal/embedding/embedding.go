// Package embedding talks only to explicitly selected local runtimes.
package embedding

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Profile binds the runtime and the operator's model revision to the vector space.
type Profile struct {
	Provider   string `json:"provider"`
	Port       uint16 `json:"port,omitempty"`
	Model      string `json:"model"`
	Revision   string `json:"revision"`
	Dimensions int    `json:"dimensions"`
	Template   string `json:"template"`
}

func (p Profile) Validate() error {
	if p.Provider != "lmstudio" && p.Provider != "openai" && p.Provider != "ollama" {
		return errors.New("embedding.provider: ожидается lmstudio, openai или ollama")
	}
	if strings.TrimSpace(p.Model) == "" || strings.TrimSpace(p.Revision) == "" || strings.ContainsAny(p.Model, "\r\n\t ") || strings.Contains(strings.ToLower(p.Model), "cloud") {
		return errors.New("embedding: нужны локальная модель и ревизия")
	}
	if p.Dimensions < 1 || p.Dimensions > 16384 {
		return errors.New("embedding.dimensions: допустимо 1…16384")
	}
	if p.Template != "plain" && p.Template != "nomic" && p.Template != "qwen3" {
		return errors.New("embedding.template: ожидается plain, nomic или qwen3")
	}
	return nil
}

func (p Profile) port() uint16 {
	if p.Port != 0 {
		return p.Port
	}
	if p.Provider == "ollama" {
		return 11434
	}
	return 1234
}

func (p Profile) Fingerprint() string {
	p.Port = p.port()
	b, _ := json.Marshal(p)
	return fmt.Sprintf("%x", sha256.Sum256(append([]byte("ork:input-v1:unit-f32:"), b...)))
}

type Role string

const (
	Query    Role = "query"
	Document Role = "document"
)

// Both adapters consume an ordered batch and return a vector per input.
type adapter func(context.Context, *Client, []string) ([][]float32, error)
type Client struct {
	profile Profile
	http    *http.Client
	batch   adapter
}

var (
	ErrUnavailable = errors.New("локальная модель недоступна или отклонила запрос")
	ErrResponse    = errors.New("некорректный ответ локальной модели")
	ErrRevision    = errors.New("ревизия локальной модели Ollama не совпадает с digest")
)

func New(ctx context.Context, p Profile, timeout time.Duration) (*Client, error) {
	if err := p.Validate(); err != nil {
		return nil, err
	}
	if timeout <= 0 {
		return nil, errors.New("нужен таймаут модели")
	}
	c := &Client{profile: p, http: &http.Client{Timeout: timeout, Transport: localTransport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, batch: openAI}
	if p.Provider == "ollama" {
		c.batch = ollama
		if err := c.Verify(ctx); err != nil {
			return nil, err
		}
		// A local Ollama daemon can proxy a remote model. Check before sending any text.
		var info struct {
			RemoteHost  string         `json:"remote_host"`
			RemoteModel string         `json:"remote_model"`
			ModelInfo   map[string]any `json:"model_info"`
		}
		if err := c.request(ctx, "/api/show", map[string]string{"model": p.Model}, &info); err != nil {
			return nil, err
		}
		if info.RemoteHost != "" || info.RemoteModel != "" || len(info.ModelInfo) == 0 {
			return nil, ErrUnavailable
		}
	}
	return c, nil
}

// No proxy lookup, DNS, auto-discovery or runtime fallback.
var localTransport = &http.Transport{IdleConnTimeout: 30 * time.Second}

// Verify checks mutable Ollama tags. OpenAI-compatible servers do not expose this digest.
func (c *Client) Verify(ctx context.Context) error {
	if c.profile.Provider != "ollama" {
		return nil
	}
	var list struct {
		Models []struct {
			Name   string `json:"name"`
			Digest string `json:"digest"`
		} `json:"models"`
	}
	if err := c.request(ctx, "/api/tags", nil, &list); err != nil {
		return err
	}
	for _, m := range list.Models {
		if m.Name == c.profile.Model {
			if m.Digest != c.profile.Revision {
				return ErrRevision
			}
			return nil
		}
	}
	return ErrUnavailable
}

func (c *Client) request(ctx context.Context, path string, body, output any) error {
	method := http.MethodGet
	var data []byte
	if body != nil {
		method = http.MethodPost
		var err error
		data, err = json.Marshal(body)
		if err != nil {
			return ErrResponse
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, fmt.Sprintf("http://127.0.0.1:%d%s", c.profile.port(), path), bytes.NewReader(data))
	if err != nil {
		return ErrUnavailable
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return ErrUnavailable
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return ErrUnavailable
	}
	const limit = 16 << 20
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || len(b) > limit {
		return ErrResponse
	}
	// JSON null is not a valid vector component or index.
	numbers := json.UnmarshalFunc(func(raw []byte, dst *float32) error {
		v, err := strconv.ParseFloat(string(raw), 32)
		*dst = float32(v)
		return err
	})
	if json.Unmarshal(b, output, json.WithUnmarshalers(numbers)) != nil {
		return ErrResponse
	}
	return nil
}

func openAI(ctx context.Context, c *Client, inputs []string) ([][]float32, error) {
	var r struct {
		Model string `json:"model"`
		Data  []struct {
			Index  *int      `json:"index"`
			Vector []float32 `json:"embedding"`
		} `json:"data"`
	}
	if err := c.request(ctx, "/v1/embeddings", map[string]any{"model": c.profile.Model, "input": inputs}, &r); err != nil {
		return nil, err
	}
	if r.Model != c.profile.Model || len(r.Data) != len(inputs) {
		return nil, ErrResponse
	}
	out := make([][]float32, len(inputs))
	for _, d := range r.Data {
		if d.Index == nil || *d.Index < 0 || *d.Index >= len(out) || out[*d.Index] != nil || len(d.Vector) == 0 {
			return nil, ErrResponse
		}
		out[*d.Index] = d.Vector
	}
	return out, nil
}

func ollama(ctx context.Context, c *Client, inputs []string) ([][]float32, error) {
	var r struct {
		Model   string      `json:"model"`
		Vectors [][]float32 `json:"embeddings"`
	}
	if err := c.request(ctx, "/api/embed", map[string]any{"model": c.profile.Model, "input": inputs, "truncate": false}, &r); err != nil {
		return nil, err
	}
	if r.Model != c.profile.Model {
		return nil, ErrResponse
	}
	return r.Vectors, nil
}

func (c *Client) Embed(ctx context.Context, role Role, texts []string) ([][]float32, error) {
	if (role != Query && role != Document) || len(texts) == 0 || len(texts) > 32 {
		return nil, errors.New("неверная роль или размер пакета")
	}
	prefix := ""
	switch c.profile.Template {
	case "nomic":
		prefix = "search_" + string(role) + ": "
	case "qwen3":
		if role == Query {
			prefix = "Instruct: Given a web search query, retrieve relevant passages that answer the query\nQuery:"
		}
	}
	inputs := make([]string, len(texts))
	for i, s := range texts {
		s = strings.TrimSpace(s)
		if s == "" || len(s) > 32768 || (c.profile.Template == "nomic" && (strings.HasPrefix(s, "search_query:") || strings.HasPrefix(s, "search_document:"))) || (c.profile.Template == "qwen3" && strings.HasPrefix(s, "Instruct:")) {
			return nil, errors.New("пустой, слишком длинный или уже размеченный вход модели")
		}
		inputs[i] = prefix + s
	}
	vectors, err := c.batch(ctx, c, inputs)
	if err != nil {
		return nil, err
	}
	if len(vectors) != len(texts) {
		return nil, ErrResponse
	}
	for _, v := range vectors {
		if len(v) != c.profile.Dimensions {
			return nil, ErrResponse
		}
		var sum float64
		for _, x := range v {
			sum += float64(x) * float64(x)
		}
		if sum == 0 || math.IsNaN(sum) || math.IsInf(sum, 0) {
			return nil, ErrResponse
		}
		norm := math.Sqrt(sum)
		for j := range v {
			v[j] = float32(float64(v[j]) / norm)
		}
	}
	return vectors, nil
}
