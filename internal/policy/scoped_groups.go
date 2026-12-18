package policy

import (
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"
)

// Internal metadata, never a configured credential group. The scheduler treats
// the union as an access boundary even when global weighted routing is enabled.
const scopedGroupPrefix = "key-policy-groups:"

func ScopedGroups(group string) ([]string, bool) {
	if !strings.HasPrefix(group, scopedGroupPrefix) {
		return nil, false
	}
	raw, err := hex.DecodeString(strings.TrimPrefix(group, scopedGroupPrefix))
	if err != nil {
		return nil, true
	}
	var groups []string
	if json.Unmarshal(raw, &groups) != nil {
		return nil, true
	}
	for _, g := range groups {
		if g == "" || strings.HasPrefix(g, scopedGroupPrefix) {
			return nil, true
		}
	}
	return groups, true
}

func scopedTargets(ref KeyAliasRef, targets []AliasTarget) []AliasTarget {
	if ref.AllowedGroups == nil {
		return targets
	}
	allowed := map[string]bool{}
	for _, g := range *ref.AllowedGroups {
		g = strings.ToLower(strings.TrimSpace(g))
		if g != "" && !strings.HasPrefix(g, scopedGroupPrefix) {
			allowed[g] = true
		}
	}
	// Targets sharing a provider/model are scheduled as one pool so a cooling
	// account cannot prevent using another authorized account for the same model.
	var out []AliasTarget
	unions := [][]string{}
	for _, target := range targets {
		if !allowed[target.Group] {
			continue
		}
		i := 0
		for i < len(out) && (out[i].Provider != target.Provider || out[i].TargetModel != target.TargetModel) {
			i++
		}
		if i == len(out) {
			out = append(out, target)
			unions = append(unions, nil)
		}
		unions[i] = append(unions[i], target.Group)
	}
	for i := range out {
		raw, _ := json.Marshal(unions[i])
		out[i].Group = scopedGroupPrefix + hex.EncodeToString(raw)
	}
	return out
}

func cloneAliasRefs(refs []KeyAliasRef) []KeyAliasRef {
	if refs == nil {
		return nil
	}
	out := append([]KeyAliasRef{}, refs...)
	for i := range out {
		if refs[i].AllowedGroups != nil {
			groups := append([]string{}, (*refs[i].AllowedGroups)...)
			out[i].AllowedGroups = &groups
		}
	}
	return out
}

// RequiresGroupFilter fails closed on older hosts that drop auth metadata.
func (s *Store) RequiresGroupFilter(headers http.Header, alias string) bool {
	key := s.findBySecret(ExtractAPIKey(headers, nil))
	if key == nil {
		return false
	}
	for _, ref := range key.Aliases {
		if ref.AllowedGroups != nil && (alias == "" || strings.EqualFold(ref.Alias, alias)) {
			return true
		}
	}
	return false
}

// PublicModelRules expands internal union groups for management clients. A
// normal UI save must never turn a scheduler metadata marker into an alias target.
func PublicModelRules(models []ModelRule) []ModelRule {
	out := make([]ModelRule, 0, len(models))
	for _, model := range models {
		groups, scoped := ScopedGroups(model.Group)
		if !scoped {
			out = append(out, model)
			continue
		}
		for _, group := range groups {
			copy := model
			copy.Group = group
			out = append(out, copy)
		}
	}
	return out
}
