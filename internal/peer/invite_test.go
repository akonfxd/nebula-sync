package peer

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestInvite_roundTripsTheCodeAndTheAddress(t *testing.T) {
	invite := Invite("3b_EMhu5a1BP--G9KMlbMFlewZIS_wF0", "https://hq.lan:8080")
	assert.Equal(t, "3b_EMhu5a1BP--G9KMlbMFlewZIS_wF0@https://hq.lan:8080", invite)

	parsed, ok := ParseInvite("  " + invite + "\n")
	assert.True(t, ok, "pasted invites arrive with whitespace around them")
	assert.Equal(t, "3b_EMhu5a1BP--G9KMlbMFlewZIS_wF0", parsed.Code)
	assert.Equal(t, "https://hq.lan:8080", parsed.Address)
}

// Without an address to put in it there is no invite, only the bare code the console already shows.
func TestInvite_isEmptyWithoutBothHalves(t *testing.T) {
	assert.Empty(t, Invite("code", ""))
	assert.Empty(t, Invite("", "http://hq.lan:8080"))
}

func TestParseInvite_refusesWhatIsNotAnInvite(t *testing.T) {
	for _, invite := range []string{
		"",
		"a-bare-join-code",
		"@http://hq.lan:8080",
		"code@",
		"code@hq.lan:8080",
		"code@ftp://hq.lan",
		"code@http://",
	} {
		_, ok := ParseInvite(invite)
		assert.False(t, ok, invite)
	}
}
