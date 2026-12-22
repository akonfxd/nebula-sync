package model

import (
	"fmt"
	"strings"

	"github.com/rs/zerolog/log"
)

type AuthResponse struct {
	Session struct {
		Valid    bool   `json:"valid"`
		Totp     bool   `json:"totp"`
		Sid      string `json:"sid"`
		Csrf     string `json:"csrf"`
		Validity int    `json:"validity"`
		Message  string `json:"message"`
	} `json:"session"`
}

type ConfigResponse struct {
	Config map[string]any `json:"config"`
}

func (c *ConfigResponse) Get(key string) map[string]any {
	value, exists := c.Config[key]
	if !exists {
		log.Warn().Msg(fmt.Sprintf("Missing key (%s) in config response", key))
		return nil
	}

	extracted, ok := value.(map[string]any)
	if !ok {
		log.Warn().Msg(fmt.Sprintf("Received unexpected type for key (%s) in config response", key))
		return nil
	}
	return extracted
}

// ConfigDetails is GET /config?detailed=true: every key as an object carrying
// its value and the flags Pi-hole set on it.
type ConfigDetails struct {
	Config map[string]any `json:"config"`
}

// Leaf walks a dotted key path, as "dns.hosts", down the nested sections.
func (c *ConfigDetails) Leaf(path string) (any, bool) {
	if c == nil {
		return nil, false
	}

	node := any(c.Config)

	for _, step := range strings.Split(path, ".") {
		section, ok := node.(map[string]any)
		if !ok {
			return nil, false
		}

		if node, ok = section[step]; !ok {
			return nil, false
		}
	}

	return node, true
}

// Value is what the key is set to. A Pi-hole that ignored the detailed
// parameter answers with the bare value instead of an object around it, and
// that is read as the value rather than as a missing key: the alternative is
// refusing to work with a Pi-hole whose records are perfectly readable.
func (c *ConfigDetails) Value(path string) (any, bool) {
	leaf, found := c.Leaf(path)
	if !found {
		return nil, false
	}

	detailed, ok := leaf.(map[string]any)
	if !ok {
		return leaf, true
	}

	value, ok := detailed["value"]

	return value, ok
}

// EnvPinned reports a key Pi-hole marked as set through FTLCONF_<key>. Writing
// one reports success and changes nothing, so the answer is only ever trusted
// when it is true: a Pi-hole that did not answer in detail pins nothing here.
func (c *ConfigDetails) EnvPinned(path string) bool {
	leaf, found := c.Leaf(path)
	if !found {
		return false
	}

	detailed, ok := leaf.(map[string]any)
	if !ok {
		return false
	}

	flags, ok := detailed["flags"].(map[string]any)
	if !ok {
		return false
	}

	pinned, ok := flags["env_var"].(bool)

	return ok && pinned
}
