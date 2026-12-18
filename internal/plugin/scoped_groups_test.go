package plugin

import (
	"cpa-key-policy/internal/policy"
	"encoding/json"
	"net/http"
	"net/url"
	"path/filepath"
	"testing"
)

func TestScopedSchedulerFailoverCannotUseUnapprovedAccount(t *testing.T) {
	for _, global := range []bool{false, true} {
		t.Run(map[bool]string{true: "global", false: "grouped"}[global], func(t *testing.T) {
			app := NewApp()
			groups := []string{"classify:main", "classify:reserve"}
			hash, _ := policy.HashKey("test-scoped-key")
			cfg := policy.Config{Enabled: true, GlobalWeightedRoundRobin: global, StateFile: filepath.Join(t.TempDir(), "state.json"),
				ClassifyRules: []policy.ClassifyRule{
					{Name: "main", Field: "filename", Pattern: "^main$", Group: "main", Enabled: true},
					{Name: "reserve", Field: "filename", Pattern: "^reserve$", Group: "reserve", Enabled: true},
					{Name: "other", Field: "filename", Pattern: "^other$", Group: "other", Enabled: true},
				},
				Aliases: []policy.AliasMapping{{Alias: "shared", Targets: []policy.AliasTarget{
					{Provider: "codex", TargetModel: "shared", Group: "classify:main"},
					{Provider: "codex", TargetModel: "shared", Group: "classify:reserve"},
					{Provider: "codex", TargetModel: "shared", Group: "classify:other"},
				}}},
				Keys: []policy.KeyConfig{{ID: "k", Enabled: true, KeyHash: hash, Aliases: []policy.KeyAliasRef{{Alias: "shared", AllowedGroups: &groups}}}}}
			cfg.Aliases = append(cfg.Aliases, policy.AliasMapping{Alias: "legacy", Targets: []policy.AliasTarget{{Provider: "codex", TargetModel: "legacy"}}})
			cfg.Keys[0].Aliases = append(cfg.Keys[0].Aliases, policy.KeyAliasRef{Alias: "legacy"})
			if err := app.store.Configure(cfg); err != nil {
				t.Fatal(err)
			}
			headers := http.Header{"Authorization": {"Bearer test-scoped-key"}}
			decision := app.store.Authenticate("POST", "/v1/responses", headers, nil, []byte(`{"model":"shared"}`))
			if !decision.Allowed {
				t.Fatal(decision.Reason)
			}
			req := SchedulerPickRequest{Provider: "codex", Model: "shared", Options: SchedulerPickOptions{Headers: headers, Metadata: map[string]any{"group": decision.Rule.Group}}, Candidates: []SchedulerAuthCandidate{
				{ID: "main", Provider: "codex", Status: "quota_exhausted", Attributes: map[string]string{"filename": "main"}},
				{ID: "reserve", Provider: "codex", Attributes: map[string]string{"filename": "reserve"}},
				{ID: "other", Provider: "codex", Weight: 100, Attributes: map[string]string{"filename": "other"}},
			}}
			for i := 0; i < 5; i++ {
				if result := schedulerPickForTest(t, app, req); result.AuthID != "reserve" {
					t.Fatalf("cross-account selection: %+v", result)
				}
			}
			req.Candidates[1].Status = "cooldown"
			assertScopedDenied(t, app, req)
			req.Candidates = nil
			assertScopedDenied(t, app, req)
			queryAuth, _ := json.Marshal(FrontendAuthRequest{Method: "POST", Path: "/v1/responses", Query: url.Values{"api_key": {"test-scoped-key"}}, Body: []byte(`{"model":"shared"}`)})
			authRaw, err := app.HandleMethod(MethodFrontendAuthAuthenticate, queryAuth)
			if err != nil {
				t.Fatal(err)
			}
			var auth FrontendAuthResponse
			if err := unmarshalOK(authRaw, &auth); err != nil {
				t.Fatal(err)
			}
			if auth.Authenticated {
				t.Fatal("query-only scoped auth must fail closed on hosts dropping metadata")
			}
			req.Options.Metadata = nil
			assertScopedDenied(t, app, req)
			legacy := req
			legacy.Model = "legacy"
			legacy.Options.Metadata = map[string]any{"requested_model": "legacy"}
			legacy.Candidates = []SchedulerAuthCandidate{{ID: "other", Provider: "codex"}}
			if got := schedulerPickForTest(t, app, legacy); got.AuthID != "other" {
				t.Fatal("legacy alias in mixed key lost nil semantics")
			}
			// PATCH with no model changes must preserve the ACL and global targets.
			resp := callManagementForTest(t, app, http.MethodPatch, "/v0/management/plugins/cpa-key-policy/keys", []byte(`{"id":"k","rpm":2}`))
			if resp.StatusCode != 200 {
				t.Fatalf("patch failed: %s", resp.Body)
			}
			var patched struct {
				Key publicKey `json:"key"`
			}
			if err := json.Unmarshal(resp.Body, &patched); err != nil {
				t.Fatal(err)
			}
			if len(patched.Key.Models) != 3 {
				t.Fatalf("PATCH returned stale model metadata: %+v", patched.Key.Models)
			}
			for _, model := range patched.Key.Models {
				if _, scoped := policy.ScopedGroups(model.Group); scoped {
					t.Fatal("internal group leaked into management model metadata")
				}
			}

			// Simulate the existing model editor saving public derived rules.
			uiPayload, _ := json.Marshal(map[string]any{"id": "k", "models": patched.Key.Models})
			uiResp := callManagementForTest(t, app, http.MethodPatch, "/v0/management/plugins/cpa-key-policy/keys", uiPayload)
			if uiResp.StatusCode != 200 {
				t.Fatalf("UI roundtrip failed: %s", uiResp.Body)
			}
			stored := app.store.Keys()[0]
			if stored.Aliases[0].AllowedGroups == nil || len(*stored.Aliases[0].AllowedGroups) != 2 {
				t.Fatal("UI roundtrip lost ACL")
			}
			for _, alias := range app.store.AliasesSnapshot() {
				if alias.Alias == "shared" && len(alias.Targets) != 3 {
					t.Fatal("derived scope escaped into global mappings")
				}
			}
		})
	}
}

func assertScopedDenied(t *testing.T, app *App, req SchedulerPickRequest) {
	t.Helper()
	raw, _ := json.Marshal(req)
	result, err := app.HandleMethod(MethodSchedulerPick, raw)
	if err != nil {
		t.Fatal(err)
	}
	var env Envelope
	if err = json.Unmarshal(result, &env); err != nil {
		t.Fatal(err)
	}
	if env.OK || env.Error == nil || env.Error.HTTPStatus != 503 {
		t.Fatalf("scope bypass: %s", result)
	}
}
