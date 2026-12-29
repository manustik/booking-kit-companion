package companion

import (
	"fmt"
	"strings"
	"testing"
)

func TestParseWebhookTargetsArrayObjectAndEnv(t *testing.T) {
	t.Setenv("OPS_HOOK_SECRET", "ops-new, ops-old")

	arrayForm := `[
		{"id": "crm", "url": "https://crm.example/hooks/booking", "secret": "crm-1,crm-2,crm-1", "events": ["booking.created", " booking.created ", "hold.*"]},
		{"url": "http://ops.internal/hook", "secret_env": "OPS_HOOK_SECRET"}
	]`
	targets, err := ParseWebhookTargets([]byte(arrayForm))
	if err != nil {
		t.Fatalf("ParseWebhookTargets(array): %v", err)
	}
	if len(targets) != 2 {
		t.Fatalf("targets = %d, want 2", len(targets))
	}
	if targets[0].ID != "crm" || targets[0].URL != "https://crm.example/hooks/booking" {
		t.Fatalf("target[0] = %+v", targets[0])
	}
	if strings.Join(targets[0].Secrets, ",") != "crm-1,crm-2" {
		t.Fatalf("crm secrets = %v", targets[0].Secrets)
	}
	if strings.Join(targets[0].Events, ",") != "booking.created,hold.*" {
		t.Fatalf("crm events = %v", targets[0].Events)
	}
	if targets[1].ID != "target-2" || targets[1].URL != "http://ops.internal/hook" {
		t.Fatalf("target[1] = %+v", targets[1])
	}
	if strings.Join(targets[1].Secrets, ",") != "ops-new,ops-old" {
		t.Fatalf("ops secrets = %v", targets[1].Secrets)
	}
	if len(targets[1].Events) != 0 {
		t.Fatalf("ops events = %v, want all", targets[1].Events)
	}

	objectForm := `{"targets": [{"id": "audit", "url": "https://audit.example/hook", "secret": "audit-secret", "events": []}]}`
	fromObject, err := ParseWebhookTargets([]byte(objectForm))
	if err != nil {
		t.Fatalf("ParseWebhookTargets(object): %v", err)
	}
	if len(fromObject) != 1 || fromObject[0].ID != "audit" || len(fromObject[0].Events) != 0 {
		t.Fatalf("object targets = %+v", fromObject)
	}
}

func TestParseWebhookTargetsValidation(t *testing.T) {
	tooMany := make([]string, 0, 65)
	for i := 0; i < 65; i++ {
		tooMany = append(tooMany, fmt.Sprintf(`{"id":"t%d","url":"https://example.test/hook","secret":"s"}`, i))
	}
	cases := map[string]string{
		"empty":            ``,
		"empty array":      `[]`,
		"empty targets":    `{"targets":[]}`,
		"not json":         `{"targets":`,
		"unknown field":    `[{"id":"a","url":"https://example.test","secrets":"typo"}]`,
		"array unknown":    `[{"id":"a","url":"https://example.test","path":"x"}]`,
		"duplicate id":     `[{"id":"a","url":"https://example.test","secret":"s"},{"id":"a","url":"https://example.test","secret":"s"}]`,
		"bad id":           `[{"id":"a b","url":"https://example.test","secret":"s"}]`,
		"long id":          `[{"id":"` + strings.Repeat("a", 65) + `","url":"https://example.test","secret":"s"}]`,
		"relative url":     `[{"id":"a","url":"/hook","secret":"s"}]`,
		"ftp url":          `[{"id":"a","url":"ftp://example.test/hook","secret":"s"}]`,
		"no host":          `[{"id":"a","url":"https://","secret":"s"}]`,
		"missing secret":   `[{"id":"a","url":"https://example.test","secret":""}]`,
		"both secrets":     `[{"id":"a","url":"https://example.test","secret":"s","secret_env":"HOME"}]`,
		"unset secret env": `[{"id":"a","url":"https://example.test","secret_env":"COMPANION_TEST_UNSET_SECRET_VAR"}]`,
		"bad event filter": `[{"id":"a","url":"https://example.test","secret":"s","events":["bad kind"]}]`,
		"bad wildcard":     `[{"id":"a","url":"https://example.test","secret":"s","events":["book*ing"]}]`,
		"too many targets": "[" + strings.Join(tooMany, ",") + "]",
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseWebhookTargets([]byte(raw)); err == nil {
				t.Fatalf("expected error for %s", name)
			}
		})
	}
}
