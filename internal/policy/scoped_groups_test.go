package policy

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"
)

func TestScopedGroupsResolutionPersistenceAndDenyEmpty(t *testing.T) {
	groups := []string{"classify:main", "classify:reserve"}
	hash, _ := HashKey("test-scoped-key")
	cfg := Config{Enabled: true, StateFile: filepath.Join(t.TempDir(), "state.json"),
		Aliases: []AliasMapping{{Alias: "shared", Targets: []AliasTarget{
			{Provider: "codex", TargetModel: "shared", Group: "classify:main"},
			{Provider: "codex", TargetModel: "shared", Group: "classify:reserve"},
			{Provider: "codex", TargetModel: "shared", Group: "classify:other"},
			{Provider: "codex", TargetModel: "shared"},
		}}}, Keys: []KeyConfig{{ID: "k", Enabled: true, KeyHash: hash, Aliases: []KeyAliasRef{{Alias: "shared", AllowedGroups: &groups}}}}}
	store := NewStore()
	if err := store.Configure(cfg); err != nil {
		t.Fatal(err)
	}
	headers := http.Header{"Authorization": {"Bearer test-scoped-key"}}
	rule, _, ok := store.Route(headers, nil, "shared")
	allowed, scoped := ScopedGroups(rule.Group)
	if !ok || !scoped || len(allowed) != 2 {
		t.Fatalf("unexpected scope: %+v %v", rule, allowed)
	}
	keys := store.Keys()
	(*keys[0].Aliases[0].AllowedGroups)[0] = "classify:other"
	if (*store.Keys()[0].Aliases[0].AllowedGroups)[0] != "classify:main" {
		t.Fatal("snapshot mutated stored scope")
	}
	if err := SaveState(cfg.StateFile, store.Keys(), nil, cfg.Aliases, nil); err != nil {
		t.Fatal(err)
	}
	restarted := NewStore()
	if err := restarted.Configure(Config{Enabled: true, StateFile: cfg.StateFile}); err != nil {
		t.Fatal(err)
	}
	rule, _, ok = restarted.Route(headers, nil, "shared")
	if _, scoped = ScopedGroups(rule.Group); !ok || !scoped {
		t.Fatal("scope lost on restart")
	}
	empty := []string{}
	key := store.Keys()[0]
	key.Models = nil
	key.Aliases[0].AllowedGroups = &empty
	if err := store.UpsertKey(key, true); err != nil {
		t.Fatal(err)
	}
	if _, _, ok = store.Route(headers, nil, "shared"); ok {
		t.Fatal("empty scope allowed routing")
	}
	var ref KeyAliasRef
	if err := json.Unmarshal([]byte(`{"alias":"shared","allowed_groups":[]}`), &ref); err != nil {
		t.Fatal(err)
	}
	if ref.AllowedGroups == nil {
		t.Fatal("explicit deny became unrestricted")
	}
}

func TestScopedUnionMetadataFailsClosed(t *testing.T) {
	for _, group := range []string{scopedGroupPrefix + "bad", scopedGroupPrefix + "bnVsbA"} {
		groups, scoped := ScopedGroups(group)
		if !scoped || len(groups) > 0 {
			t.Fatal("malformed scope must deny")
		}
	}
}
