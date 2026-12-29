package daemon

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/BurntSushi/toml"

	"rex-tg/internal/agents/claude"
	"rex-tg/internal/store"
)

// codexConfigModels uses the home that owns the linked transcript, not the
// daemon's environment (which can belong to a different Codex profile).
func codexConfigModels(conv store.Conversation) []string {
	root := transcriptProfile(conv.Transcript, "sessions", "archived_sessions")
	if root == "" {
		return nil
	}
	var settings struct {
		Catalog string `toml:"model_catalog_json"`
	}
	path := filepath.Join(root, "models_cache.json")
	if b, err := readCatalogFile(filepath.Join(root, "config.toml")); err == nil {
		if _, err := toml.Decode(string(b), &settings); err != nil {
			return nil
		}
		if settings.Catalog != "" {
			path = settings.Catalog
			if !filepath.IsAbs(path) {
				path = filepath.Join(root, path)
			}
		}
	} else if !os.IsNotExist(err) {
		return nil
	}
	var catalog struct {
		Models []struct {
			Slug       string `json:"slug"`
			Visibility string `json:"visibility"`
		} `json:"models"`
	}
	b, err := readCatalogFile(path)
	if err != nil || json.Unmarshal(b, &catalog) != nil {
		return nil
	}
	var out []string
	for _, m := range catalog.Models {
		if m.Visibility == "list" && strings.TrimSpace(m.Slug) != "" {
			out = append(out, m.Slug)
		}
	}
	return out
}

func transcriptProfile(path string, markers ...string) string {
	if !filepath.IsAbs(path) {
		return ""
	}
	for dir := filepath.Dir(path); dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		for _, marker := range markers {
			if filepath.Base(dir) == marker {
				return filepath.Dir(dir)
			}
		}
	}
	return ""
}

type claudePickerOption struct {
	Model string `json:"model"`
}

type claudeModelPicker struct {
	Options               []claudePickerOption `json:"options"`
	ReplaceBuiltInOptions bool                 `json:"replaceBuiltInOptions"`
}

type claudeModelSettings struct {
	AvailableModels      *[]string          `json:"availableModels"`
	AvailableModelsMatch string             `json:"availableModelsMatch"`
	ModelPicker          *claudeModelPicker `json:"modelPicker"`
}

// claudeModelChoices returns the models of the adapter's file that the Claude
// settings of this session allow.
func claudeModelChoices(conv store.Conversation, managed string, models []string) []string {
	allowed, picker, ok := claudeModelRules(conv, managed)
	if !ok {
		return nil
	}
	var out []string
	for _, id := range models {
		if picker != nil && picker.ReplaceBuiltInOptions && !claudeAllows(picker.names(), id, true) {
			continue
		}
		if allowed == nil || claudeAllows(allowed.names, id, allowed.exact) {
			out = append(out, id)
		}
	}
	return out
}

func (p claudeModelPicker) names() []string {
	var out []string
	for _, o := range p.Options {
		out = append(out, o.Model)
	}
	return out
}

type claudeAllowlist struct {
	names []string
	exact bool
}

// claudeAllows tells whether a list of families ("sonnet"), version prefixes,
// and full IDs has a model.
func claudeAllows(names []string, id string, exact bool) bool {
	for _, name := range names {
		name = claude.PlainModel(strings.ToLower(strings.TrimSpace(name)))
		if name != "" && (name == id || strings.HasPrefix(id, "claude-"+name+"-") || !exact && strings.HasPrefix(id, name+"-")) {
			return true
		}
	}
	return false
}

// claudeModelRules reads the managed and session-local settings: the
// availableModels allowlist (nil when there is none), and the picker's lineup.
// ok is false when a settings file cannot be read.
func claudeModelRules(conv store.Conversation, managed string) (allow *claudeAllowlist, picker *claudeModelPicker, ok bool) {
	read := func(path string) (claudeModelSettings, bool, bool) {
		var cfg claudeModelSettings
		b, err := readCatalogFile(path)
		if os.IsNotExist(err) {
			return cfg, false, true
		}
		if err != nil || json.Unmarshal(b, &cfg) != nil {
			return cfg, false, false
		}
		return cfg, true, true
	}
	managedCfg, _, ok := read(managed)
	if !ok {
		return nil, nil, false
	}

	var allowed []string
	allowedFound := false
	matchMode := managedCfg.AvailableModelsMatch
	if managedCfg.AvailableModels != nil {
		allowed = append(allowed, (*managedCfg.AvailableModels)...)
		allowedFound = true
	}

	var userCfg claudeModelSettings
	var paths []struct {
		path string
		user bool
	}
	if profile := transcriptProfile(conv.Transcript, "projects"); profile != "" {
		paths = append(paths, struct {
			path string
			user bool
		}{filepath.Join(profile, "settings.json"), true})
	}
	if filepath.IsAbs(conv.CWD) {
		paths = append(paths,
			struct {
				path string
				user bool
			}{filepath.Join(conv.CWD, ".claude", "settings.json"), false},
			struct {
				path string
				user bool
			}{filepath.Join(conv.CWD, ".claude", "settings.local.json"), false},
		)
	}
	for _, source := range paths {
		cfg, _, ok := read(source.path)
		if !ok {
			return nil, nil, false
		}
		if source.user {
			userCfg = cfg
		}
		if cfg.AvailableModels != nil && managedCfg.AvailableModels == nil {
			allowed = append(allowed, (*cfg.AvailableModels)...)
			allowedFound = true
		}
	}

	if allowedFound {
		allow = &claudeAllowlist{names: allowed, exact: matchMode == "exact"}
	}
	picker = managedCfg.ModelPicker
	if picker == nil {
		picker = userCfg.ModelPicker
	}
	return allow, picker, true
}
