package companion

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
)

// WebhookTarget is one independently configured webhook destination. Every target has its own
// URL, its own secret list (newest first, for rotation) and an optional event allowlist.
type WebhookTarget struct {
	ID      string
	URL     string
	Secrets []string
	Events  []string
}

type rawWebhookTarget struct {
	ID        string   `json:"id"`
	URL       string   `json:"url"`
	Secret    string   `json:"secret"`
	SecretEnv string   `json:"secret_env"`
	Events    []string `json:"events"`
}

// ParseWebhookTargets parses a JSON array of targets or an object of the form
// {"targets": [...]}. Each target needs a unique id (generated as target-N when omitted), an
// absolute http(s) url, a non-empty secret or secret_env (the env var holds the comma-separated
// secret list) and optional events patterns (exact kinds or trailing `*` prefixes). Unknown JSON
// fields are rejected so typos like "secrets" fail at startup.
func ParseWebhookTargets(data []byte) ([]WebhookTarget, error) {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" {
		return nil, errors.New("webhook targets configuration is empty")
	}
	var raw []rawWebhookTarget
	decoder := json.NewDecoder(strings.NewReader(trimmed))
	decoder.DisallowUnknownFields()
	if strings.HasPrefix(trimmed, "[") {
		if err := decoder.Decode(&raw); err != nil {
			return nil, fmt.Errorf("parse webhook targets: %w", err)
		}
	} else {
		var document struct {
			Targets []rawWebhookTarget `json:"targets"`
		}
		if err := decoder.Decode(&document); err != nil {
			return nil, fmt.Errorf("parse webhook targets: %w", err)
		}
		raw = document.Targets
	}
	if len(raw) == 0 {
		return nil, errors.New("webhook targets configuration contains no targets")
	}
	if len(raw) > 64 {
		return nil, errors.New("webhook targets configuration has more than 64 targets")
	}

	targets := make([]WebhookTarget, 0, len(raw))
	seen := make(map[string]bool, len(raw))
	for index, item := range raw {
		id := strings.TrimSpace(item.ID)
		if id == "" {
			id = fmt.Sprintf("target-%d", index+1)
		}
		if len(id) > 64 {
			return nil, fmt.Errorf("webhook target %d: id must be at most 64 characters", index+1)
		}
		for _, char := range id {
			if !(char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char >= '0' && char <= '9' || char == '.' || char == '_' || char == '-') {
				return nil, fmt.Errorf("webhook target %q: id may only contain letters, digits, '.', '_' and '-'", id)
			}
		}
		if seen[id] {
			return nil, fmt.Errorf("duplicate webhook target id %q", id)
		}
		seen[id] = true

		parsedURL, err := url.Parse(strings.TrimSpace(item.URL))
		if err != nil || (parsedURL.Scheme != "http" && parsedURL.Scheme != "https") || parsedURL.Host == "" {
			return nil, fmt.Errorf("webhook target %q: url must be an absolute http(s) URL", id)
		}

		secretEnv := strings.TrimSpace(item.SecretEnv)
		if strings.TrimSpace(item.Secret) != "" && secretEnv != "" {
			return nil, fmt.Errorf("webhook target %q: set either secret or secret_env, not both", id)
		}
		secretValue := item.Secret
		if secretEnv != "" {
			secretValue = os.Getenv(secretEnv)
			if strings.TrimSpace(secretValue) == "" {
				return nil, fmt.Errorf("webhook target %q: environment variable %s is unset or empty", id, secretEnv)
			}
		}
		secrets := splitSecrets(secretValue)
		if len(secrets) == 0 {
			return nil, fmt.Errorf("webhook target %q: a non-empty secret (or secret_env) is required", id)
		}

		events, err := normalizeEventFilters(item.Events)
		if err != nil {
			return nil, fmt.Errorf("webhook target %q: %w", id, err)
		}
		targets = append(targets, WebhookTarget{
			ID:      id,
			URL:     parsedURL.String(),
			Secrets: secrets,
			Events:  events,
		})
	}
	return targets, nil
}

// splitSecrets splits a comma-separated secret list (newest first), trimming whitespace and
// dropping empty entries and duplicates while preserving order.
func splitSecrets(raw string) []string {
	var secrets []string
	seen := map[string]bool{}
	for _, part := range strings.Split(raw, ",") {
		secret := strings.TrimSpace(part)
		if secret == "" || seen[secret] {
			continue
		}
		seen[secret] = true
		secrets = append(secrets, secret)
	}
	return secrets
}

// normalizeEventFilters trims, deduplicates and validates event kind patterns (exact kinds or a
// single trailing `*` prefix wildcard such as `booking.*`).
func normalizeEventFilters(patterns []string) ([]string, error) {
	var filters []string
	seen := map[string]bool{}
	for _, pattern := range patterns {
		pattern = strings.TrimSpace(pattern)
		if pattern == "" {
			continue
		}
		for _, char := range pattern {
			if !(char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char >= '0' && char <= '9' || char == '.' || char == '_' || char == '-' || char == '*') {
				return nil, fmt.Errorf("invalid event filter %q (use event kinds or prefixes like booking.*)", pattern)
			}
		}
		if strings.Count(pattern, "*") > 1 || (strings.Contains(pattern, "*") && !strings.HasSuffix(pattern, "*")) {
			return nil, fmt.Errorf("invalid event filter %q (only a trailing * is supported)", pattern)
		}
		if !seen[pattern] {
			seen[pattern] = true
			filters = append(filters, pattern)
		}
	}
	return filters, nil
}

// kindAllowed reports whether event kind passes an optional pattern list.
func kindAllowed(events []string, kind string) bool {
	if len(events) == 0 {
		return true
	}
	for _, pattern := range events {
		if pattern == kind {
			return true
		}
		if prefix, ok := strings.CutSuffix(pattern, "*"); ok && strings.HasPrefix(kind, prefix) {
			return true
		}
	}
	return false
}
