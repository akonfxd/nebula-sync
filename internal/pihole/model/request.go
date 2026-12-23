package model

import "slices"

type AuthRequest struct {
	Password string `json:"password"`
}

type PostGravityRequest struct {
	Group             bool `json:"group"`
	Adlist            bool `json:"adlist"`
	AdlistByGroup     bool `json:"adlist_by_group"`
	Domainlist        bool `json:"domainlist"`
	DomainlistByGroup bool `json:"domainlist_by_group"`
	Client            bool `json:"client"`
	ClientByGroup     bool `json:"client_by_group"`
}

type PostTeleporterRequest struct {
	Config     bool               `json:"config"`
	DHCPLeases bool               `json:"dhcp_leases"`
	Gravity    PostGravityRequest `json:"gravity"`
}

type PatchConfig struct {
	DNS      map[string]any `json:"dns"`
	DHCP     map[string]any `json:"dhcp"`
	NTP      map[string]any `json:"ntp"`
	Resolver map[string]any `json:"resolver"`
	Database map[string]any `json:"database"`
	Misc     map[string]any `json:"misc"`
	Debug    map[string]any `json:"debug"`
}

type PatchConfigRequest struct {
	Config PatchConfig `json:"config"`
}

// WithoutPinned is the request minus every key the Pi-hole pins to its environment,
// which FTL refuses to change; it never modifies the receiver, whose maps the primary's response shares.
func (r *PatchConfigRequest) WithoutPinned(details *ConfigDetails) (*PatchConfigRequest, []string) {
	if r == nil || details == nil {
		return r, nil
	}

	dropped := []string{}
	strip := func(section string, values map[string]any) map[string]any {
		kept, removed := withoutPinned(details, section, values)
		dropped = append(dropped, removed...)

		return kept
	}

	request := &PatchConfigRequest{Config: PatchConfig{
		DNS:      strip("dns", r.Config.DNS),
		DHCP:     strip("dhcp", r.Config.DHCP),
		NTP:      strip("ntp", r.Config.NTP),
		Resolver: strip("resolver", r.Config.Resolver),
		Database: strip("database", r.Config.Database),
		Misc:     strip("misc", r.Config.Misc),
		Debug:    strip("debug", r.Config.Debug),
	}}

	slices.Sort(dropped)

	return request, dropped
}

// withoutPinned copies one section, leaving out pinned leaves and any subsection they empty.
func withoutPinned(details *ConfigDetails, prefix string, values map[string]any) (map[string]any, []string) {
	if values == nil {
		return nil, nil
	}

	kept := make(map[string]any, len(values))
	dropped := []string{}

	for key, value := range values {
		path := prefix + "." + key

		if nested, ok := value.(map[string]any); ok {
			copied, removed := withoutPinned(details, path, nested)
			dropped = append(dropped, removed...)

			if len(copied) > 0 || len(removed) == 0 {
				kept[key] = copied
			}

			continue
		}

		if details.EnvPinned(path) {
			dropped = append(dropped, path)

			continue
		}

		kept[key] = value
	}

	if len(kept) == 0 && len(dropped) > 0 {
		return nil, dropped
	}

	return kept, dropped
}
