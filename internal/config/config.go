package config

import (
	"fmt"
	"slices"
	"sort"
	"strings"
)

const (
	NotesRef            = "refs/notes/lamel"
	ConfigRef           = "refs/notes/lamel-config"
	ConfigFileName      = "config.json"
	ConfigSchemaVersion = 1
	EncryptionNone      = "none"
	EncryptionAge       = "age"
)

type Recipient struct {
	Key   string `json:"key"`
	Label string `json:"label,omitempty"`
}

type RepoConfig struct {
	Version    int         `json:"v"`
	Encryption string      `json:"encryption"`
	Recipients []Recipient `json:"recipients,omitempty"`
}

func DefaultRepoConfig() RepoConfig {
	return RepoConfig{Version: ConfigSchemaVersion, Encryption: EncryptionNone}
}

func (c RepoConfig) Validate() error {
	if c.Version != ConfigSchemaVersion {
		return fmt.Errorf("unsupported config version %d", c.Version)
	}
	switch c.Encryption {
	case EncryptionNone:
	case EncryptionAge:
		if len(c.Recipients) == 0 {
			return fmt.Errorf("age encryption requires a recipient")
		}
	default:
		return fmt.Errorf("unknown encryption %q", c.Encryption)
	}
	seen := make(map[string]bool, len(c.Recipients))
	for _, r := range c.Recipients {
		if !strings.HasPrefix(r.Key, "age1") || strings.TrimSpace(r.Key) != r.Key {
			return fmt.Errorf("invalid recipient key %q", r.Key)
		}
		if seen[r.Key] {
			return fmt.Errorf("duplicate recipient %q", r.Key)
		}
		seen[r.Key] = true
	}
	return nil
}

func (c *RepoConfig) AddRecipient(key, label string) bool {
	key = strings.TrimSpace(key)
	label = strings.TrimSpace(label)
	for i, r := range c.Recipients {
		if r.Key == key {
			if r.Label == label {
				return false
			}
			c.Recipients[i].Label = label
			return true
		}
	}
	c.Recipients = append(c.Recipients, Recipient{key, label})
	c.sortRecipients()
	return true
}

func (c *RepoConfig) sortRecipients() {
	sort.Slice(c.Recipients, func(i, j int) bool { return c.Recipients[i].Key < c.Recipients[j].Key })
}

func (c *RepoConfig) RemoveRecipient(key string) bool {
	key = strings.TrimSpace(key)
	for i, r := range c.Recipients {
		if r.Key == key {
			c.Recipients = slices.Delete(c.Recipients, i, i+1)
			return true
		}
	}
	return false
}

func (c RepoConfig) RecipientKeys() []string {
	keys := make([]string, len(c.Recipients))
	for i, r := range c.Recipients {
		keys[i] = r.Key
	}
	return keys
}

func MergeRepoConfigs(a, b RepoConfig) RepoConfig {
	labels := make(map[string]string)
	for _, cfg := range []RepoConfig{a, b} {
		for _, r := range cfg.Recipients {
			old := labels[r.Key]
			if old == "" || (r.Label != "" && r.Label < old) {
				labels[r.Key] = r.Label
			}
		}
	}
	result := DefaultRepoConfig()
	for key, label := range labels {
		result.Recipients = append(result.Recipients, Recipient{key, label})
	}
	result.sortRecipients()
	if len(labels) > 0 && (a.Encryption == EncryptionAge || b.Encryption == EncryptionAge) {
		result.Encryption = EncryptionAge
	}
	return result
}
