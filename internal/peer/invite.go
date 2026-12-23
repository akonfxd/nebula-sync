package peer

import (
	"net/url"
	"strings"
)

// inviteSeparator splits an invite; join codes are base64url, which never contains it.
const inviteSeparator = "@"

// Invite bundles a join code with the address to present it at, so an operator pastes one thing.
func Invite(code, address string) string {
	if code == "" || address == "" {
		return ""
	}

	return code + inviteSeparator + address
}

// Invitation is an invite taken apart.
type Invitation struct {
	Code    string
	Address string
}

// ParseInvite splits an invite back into its code and address, refusing anything that is not one.
func ParseInvite(invite string) (Invitation, bool) {
	code, address, found := strings.Cut(strings.TrimSpace(invite), inviteSeparator)
	if !found || code == "" {
		return Invitation{}, false
	}

	parsed, err := url.Parse(address)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return Invitation{}, false
	}

	return Invitation{Code: code, Address: address}, true
}
