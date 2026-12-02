package main

import (
	"io"
	"maps"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gastownhall/gascity/internal/config"
	"github.com/gastownhall/gascity/internal/fsys"
	"github.com/gastownhall/gascity/internal/runtime"
	workertranscript "github.com/gastownhall/gascity/internal/worker/transcript"
)

func upstreamTestParams(t *testing.T, city *config.City) *agentBuildParams {
	t.Helper()
	cityPath := t.TempDir()
	writeTemplateResolveCityConfig(t, cityPath, "file")
	return &agentBuildParams{
		city:       city,
		cityName:   "city",
		cityPath:   cityPath,
		workspace:  &config.Workspace{Provider: "test"},
		providers:  map[string]config.ProviderSpec{"test": {Command: "echo", PromptMode: "none"}},
		lookPath:   func(string) (string, error) { return "/bin/echo", nil },
		fs:         fsys.OSFS{},
		beaconTime: time.Unix(0, 0),
		beadNames:  make(map[string]string),
		stderr:     io.Discard,
	}
}

// The Upstream axis end-to-end: a selected upstream injects its serving env
// (with $VAR refs resolved from the controller env) into the session Config.Env,
// and the selected NAME flows to Config.Upstream — so switching upstream moves
// LaunchFingerprint (a B2.3 warm relaunch) while the credential value stays out
// of every fingerprint.
func TestResolveTemplateInjectsUpstreamServingEnv(t *testing.T) {
	t.Setenv("MY_ANTHROPIC_KEY", "sk-ant-secret")
	city := &config.City{Upstreams: map[string]config.UpstreamSpec{
		"bedrock": {Env: map[string]string{
			"ANTHROPIC_BASE_URL": "https://bedrock.example/anthropic",
			"ANTHROPIC_API_KEY":  "$MY_ANTHROPIC_KEY",
		}},
	}}
	params := upstreamTestParams(t, city)
	agent := &config.Agent{Name: "runner", Upstream: "bedrock"}

	tp, err := resolveTemplate(params, agent, agent.QualifiedName(), nil)
	if err != nil {
		t.Fatalf("resolveTemplate: %v", err)
	}
	if tp.Upstream != "bedrock" {
		t.Errorf("tp.Upstream = %q, want bedrock", tp.Upstream)
	}
	if got := tp.Env["ANTHROPIC_BASE_URL"]; got != "https://bedrock.example/anthropic" {
		t.Errorf("ANTHROPIC_BASE_URL = %q, want the upstream base url", got)
	}
	if got := tp.Env["ANTHROPIC_API_KEY"]; got != "sk-ant-secret" {
		t.Errorf("ANTHROPIC_API_KEY = %q, want the $VAR-resolved secret", got)
	}

	cfg := templateParamsToConfig(tp)
	if cfg.Upstream != "bedrock" {
		t.Errorf("cfg.Upstream = %q, want bedrock", cfg.Upstream)
	}
	if cfg.Env["ANTHROPIC_API_KEY"] != "sk-ant-secret" {
		t.Errorf("serving secret lost from cfg.Env")
	}
	// Switching the upstream NAME moves LaunchFingerprint (→ relaunch).
	switched := cfg
	switched.Upstream = "anthropic"
	if runtime.LaunchFingerprint(cfg) == runtime.LaunchFingerprint(switched) {
		t.Error("switching upstream name must move LaunchFingerprint (so the reconciler relaunches)")
	}
}

// The same ABSTRACT upstream renders onto different env-var names per harness
// (claude → ANTHROPIC_*, codex → OPENAI_*) via the provider's upstream_env
// binding — the harness-portability payoff.
func TestResolveTemplateRendersAbstractUpstreamPerHarness(t *testing.T) {
	t.Setenv("BEDROCK_KEY", "sk-bedrock")
	city := &config.City{Upstreams: map[string]config.UpstreamSpec{
		"bedrock": {BaseURL: "https://bedrock.example/anthropic", APIKey: "$BEDROCK_KEY"},
	}}
	for _, tc := range []struct {
		harness                   string
		binding                   config.UpstreamEnvBinding
		baseKey, keyKey, otherKey string
	}{
		{"claude", config.UpstreamEnvBinding{BaseURL: "ANTHROPIC_BASE_URL", APIKey: "ANTHROPIC_API_KEY"}, "ANTHROPIC_BASE_URL", "ANTHROPIC_API_KEY", "OPENAI_API_KEY"},
		{"codex", config.UpstreamEnvBinding{BaseURL: "OPENAI_BASE_URL", APIKey: "OPENAI_API_KEY"}, "OPENAI_BASE_URL", "OPENAI_API_KEY", "ANTHROPIC_API_KEY"},
	} {
		t.Run(tc.harness, func(t *testing.T) {
			// The otherKey assertion below is about what the UPSTREAM BINDING
			// renders, but tp.Env is the merged session env, and
			// processenv.ProviderProcessPassthroughEnv deliberately forwards
			// every IsProviderCredentialEnv key it finds in os.Environ() so an
			// agent can reach whatever providers the controller can. On a
			// developer or fleet box that exports the other harness's key, that
			// forwarding — not the binding — puts otherKey in the map. Pin it
			// empty: the sweep skips empty values, so the only thing left that
			// can write otherKey is the binding under test.
			t.Setenv(tc.otherKey, "")

			params := upstreamTestParams(t, city)
			params.providers = map[string]config.ProviderSpec{"test": {Command: "echo", PromptMode: "none", UpstreamEnv: tc.binding}}
			agent := &config.Agent{Name: "runner", Upstream: "bedrock"}
			tp, err := resolveTemplate(params, agent, agent.QualifiedName(), nil)
			if err != nil {
				t.Fatalf("resolveTemplate: %v", err)
			}
			if got := tp.Env[tc.baseKey]; got != "https://bedrock.example/anthropic" {
				t.Errorf("%s = %q, want the bedrock base url", tc.baseKey, got)
			}
			if got := tp.Env[tc.keyKey]; got != "sk-bedrock" {
				t.Errorf("%s = %q, want the $VAR-resolved key", tc.keyKey, got)
			}
			if _, ok := tp.Env[tc.otherKey]; ok {
				t.Errorf("%s should not be set (renders only to this harness's binding)", tc.otherKey)
			}
		})
	}
}

// A GATEWAY harness (no single binding) works when the upstream names its own
// target env var (*_env override). Precedence: upstream override > harness
// binding. This handles opencode fronting groq/cerebras where the credential env
// is upstream-dependent.
func TestResolveTemplateUpstreamEnvNameOverride(t *testing.T) {
	t.Setenv("GROQ_KEY", "gsk-secret")
	city := &config.City{Upstreams: map[string]config.UpstreamSpec{
		"groq": {APIKey: "$GROQ_KEY", APIKeyEnv: "GROQ_API_KEY"},
	}}
	params := upstreamTestParams(t, city) // provider "test" declares NO harness binding
	agent := &config.Agent{Name: "runner", Upstream: "groq"}
	tp, err := resolveTemplate(params, agent, agent.QualifiedName(), nil)
	if err != nil {
		t.Fatalf("resolveTemplate: %v", err)
	}
	if got := tp.Env["GROQ_API_KEY"]; got != "gsk-secret" {
		t.Errorf("GROQ_API_KEY = %q, want the $VAR-resolved key (upstream override)", got)
	}
}

// An abstract upstream field with no matching harness binding is a hard error
// (config-surface §4: never a silent no-op).
func TestResolveTemplateAbstractUpstreamNoBindingErrors(t *testing.T) {
	city := &config.City{Upstreams: map[string]config.UpstreamSpec{
		"bedrock": {BaseURL: "https://bedrock.example/anthropic"},
	}}
	params := upstreamTestParams(t, city) // provider "test" declares no upstream_env binding
	agent := &config.Agent{Name: "runner", Upstream: "bedrock"}
	if _, err := resolveTemplate(params, agent, agent.QualifiedName(), nil); err == nil {
		t.Fatal("expected an error: abstract upstream field with no harness binding")
	}
}

func TestResolveTemplateRejectsUnknownUpstream(t *testing.T) {
	params := upstreamTestParams(t, &config.City{})
	agent := &config.Agent{Name: "runner", Upstream: "nope"}
	if _, err := resolveTemplate(params, agent, agent.QualifiedName(), nil); err == nil {
		t.Fatal("expected an error when an agent selects an undeclared upstream")
	}
}

// No upstream selected is behavior-identical: no Config.Upstream, no injected
// serving env.
func TestResolveTemplateNoUpstreamIsInert(t *testing.T) {
	params := upstreamTestParams(t, &config.City{})
	agent := &config.Agent{Name: "runner"}
	tp, err := resolveTemplate(params, agent, agent.QualifiedName(), nil)
	if err != nil {
		t.Fatalf("resolveTemplate: %v", err)
	}
	if tp.Upstream != "" {
		t.Errorf("tp.Upstream = %q, want empty", tp.Upstream)
	}
	if templateParamsToConfig(tp).Upstream != "" {
		t.Error("cfg.Upstream should be empty when no upstream is selected")
	}
}

// Abstract credentials must not land in environment keys consumed as public
// fingerprint data, regardless of where the binding came from.
func TestResolveTemplateRejectsCredentialDestinationCollisions(t *testing.T) {
	for _, tc := range []struct {
		name, field, destination, source string
	}{
		{"api override fingerprint", "api_key", "GC_CITY", "override"},
		{"token override fingerprint", "auth_token", "GC_CITY", "override"},
		{"api binding fingerprint", "api_key", "GC_CITY", "binding"},
		{"token binding fingerprint", "auth_token", "GC_CITY", "binding"},
		{"api override claude", "api_key", "CLAUDE_CONFIG_DIR", "override"},
		{"token override claude", "auth_token", "CLAUDE_CONFIG_DIR", "override"},
		{"api binding claude", "api_key", "CLAUDE_CONFIG_DIR", "binding"},
		{"token binding claude", "auth_token", "CLAUDE_CONFIG_DIR", "binding"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := config.UpstreamSpec{}
			binding := config.UpstreamEnvBinding{}
			if tc.field == "api_key" {
				spec.APIKey = "fixture-value"
				if tc.source == "override" {
					spec.APIKeyEnv = tc.destination
				} else {
					binding.APIKey = tc.destination
				}
			} else {
				spec.AuthToken = "fixture-value"
				if tc.source == "override" {
					spec.AuthTokenEnv = tc.destination
				} else {
					binding.AuthToken = tc.destination
				}
			}
			params := upstreamTestParams(t, &config.City{Upstreams: map[string]config.UpstreamSpec{"selected": spec}})
			params.providers = map[string]config.ProviderSpec{"test": {Command: "echo", PromptMode: "none", UpstreamEnv: binding}}
			a := &config.Agent{Name: "runner", Upstream: "selected"}
			_, err := resolveTemplate(params, a, a.QualifiedName(), nil)
			if err == nil {
				t.Fatal("expected credential destination rejection")
			}
			if !strings.Contains(err.Error(), tc.field+" targets an environment variable reserved for non-credential use") {
				t.Fatal("expected the reserved credential destination rejection")
			}
			if strings.Contains(err.Error(), "fixture-value") {
				t.Fatal("error disclosed credential value")
			}
		})
	}
}

func TestResolveTemplatePreservesAllowedUpstreamDestinations(t *testing.T) {
	rawDir := t.TempDir()
	spec := config.UpstreamSpec{BaseURL: "fixture-url", BaseURLEnv: "GC_CITY", APIKey: "fixture-key", APIKeyEnv: "CUSTOM_PROVIDER_KEY", AuthToken: "fixture-token", AuthTokenEnv: "CUSTOM_PROVIDER_TOKEN", Env: map[string]string{"CLAUDE_CONFIG_DIR": rawDir}}
	params := upstreamTestParams(t, &config.City{Upstreams: map[string]config.UpstreamSpec{"selected": spec}})
	params.providers = map[string]config.ProviderSpec{"test": {Command: "echo", PromptMode: "none", UpstreamEnv: config.UpstreamEnvBinding{APIKey: "CLAUDE_CONFIG_DIR", AuthToken: "CLAUDE_CONFIG_DIR"}}}
	a := &config.Agent{Name: "runner", Upstream: "selected"}
	tp, err := resolveTemplate(params, a, a.QualifiedName(), nil)
	if err != nil {
		t.Fatalf("supported bindings rejected: %v", err)
	}
	for _, key := range []string{"GC_CITY", "CUSTOM_PROVIDER_KEY", "CUSTOM_PROVIDER_TOKEN", "CLAUDE_CONFIG_DIR"} {
		if tp.Env[key] == "" {
			t.Errorf("expected %s to remain populated", key)
		}
	}
	if tp.Env["GC_CITY"] != "fixture-url" || tp.Env["CLAUDE_CONFIG_DIR"] != rawDir {
		t.Error("BaseURL or raw environment semantics changed")
	}
	if root, ok := workertranscript.ClaudeConfigProjectsRoot(tp.Env); !ok || root != filepath.Join(rawDir, "projects") {
		t.Error("raw Claude configuration did not reach transcript discovery")
	}
	cfg := templateParamsToConfig(tp)
	changed := cfg
	changed.Env = maps.Clone(cfg.Env)
	changed.Env["CUSTOM_PROVIDER_KEY"] = "other-fixture"
	changed.Env["CUSTOM_PROVIDER_TOKEN"] = "other-fixture"
	if runtime.ConfigFingerprint(cfg) != runtime.ConfigFingerprint(changed) {
		t.Error("supported credential values changed the config fingerprint")
	}
}

func TestResolveTemplatePreservesCredentialHarnessBindings(t *testing.T) {
	spec := config.UpstreamSpec{APIKey: "fixture-key", AuthToken: "fixture-token"}
	params := upstreamTestParams(t, &config.City{Upstreams: map[string]config.UpstreamSpec{"selected": spec}})
	params.providers = map[string]config.ProviderSpec{"test": {Command: "echo", PromptMode: "none", UpstreamEnv: config.UpstreamEnvBinding{APIKey: "PROVIDER_KEY", AuthToken: "PROVIDER_TOKEN"}}}
	a := &config.Agent{Name: "runner", Upstream: "selected"}
	tp, err := resolveTemplate(params, a, a.QualifiedName(), nil)
	if err != nil {
		t.Fatalf("supported harness bindings rejected: %v", err)
	}
	if tp.Env["PROVIDER_KEY"] == "" || tp.Env["PROVIDER_TOKEN"] == "" {
		t.Error("expected both harness credential bindings to remain populated")
	}
}
