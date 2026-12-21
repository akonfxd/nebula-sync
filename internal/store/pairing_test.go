package store

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lovelaze/nebula-sync/internal/cluster"
)

const testJoinTTL = 10 * time.Minute

// namedStore opens a store that already has a cluster identity, which is what
// every pairing path requires before it will do anything.
func namedStore(t *testing.T, name string) *Store {
	t.Helper()

	store := openTestStore(t, testDBPath(t), testKeyHex)

	_, err := store.SaveClusterSelf(t.Context(), name, "http://"+name+".test:8080")
	require.NoError(t, err)

	return store
}

func TestStore_ClusterSelf_isAbsentUntilTheInstanceIsNamed(t *testing.T) {
	store := openTestStore(t, testDBPath(t), testKeyHex)

	_, err := store.ClusterSelf(t.Context())

	require.ErrorIs(t, err, ErrSelfRequired,
		"an unnamed instance is the single site case, not a missing row")
}

func TestStore_SaveClusterSelf_renamesRatherThanAddingASecondSelf(t *testing.T) {
	store := namedStore(t, "hq")

	renamed, err := store.SaveClusterSelf(t.Context(), "headquarters", "http://hq.test:8080")
	require.NoError(t, err)

	members, err := store.ClusterMembers(t.Context())
	require.NoError(t, err)

	require.Len(t, members, 1)
	assert.Equal(t, "headquarters", renamed.Name)
	assert.True(t, members[0].IsSelf)
}

func TestStore_SaveClusterSelf_refusesAnAddressAPeerCouldNotDial(t *testing.T) {
	store := openTestStore(t, testDBPath(t), testKeyHex)

	_, err := store.SaveClusterSelf(t.Context(), "hq", "hq.test:8080")

	require.ErrorIs(t, err, ErrMemberURL)
}

func TestStore_DeleteClusterMember_refusesToDeleteThisInstance(t *testing.T) {
	store := namedStore(t, "hq")

	self, err := store.ClusterSelf(t.Context())
	require.NoError(t, err)

	err = store.DeleteClusterMember(t.Context(), self.ID)

	require.ErrorIs(t, err, ErrSelfProtected)
}

func TestStore_CreateJoinCode_needsAnIdentityToInviteWith(t *testing.T) {
	store := openTestStore(t, testDBPath(t), testKeyHex)

	_, _, err := store.CreateJoinCode(t.Context(), cluster.FullScope(), 0, testJoinTTL)

	require.ErrorIs(t, err, ErrSelfRequired)
}

// The code is shown once, at minting, and stored only as a digest. Nothing that
// reads the table afterwards can reproduce it.
func TestStore_CreateJoinCode_isTheOnlyTimeTheCodeExists(t *testing.T) {
	store := namedStore(t, "branch")

	code, minted, err := store.CreateJoinCode(t.Context(), cluster.Scope{cluster.KindHosts}, 7, testJoinTTL)
	require.NoError(t, err)
	require.NotEmpty(t, code)

	codes, err := store.JoinCodes(t.Context())
	require.NoError(t, err)

	require.Len(t, codes, 1)
	assert.Equal(t, minted.ID, codes[0].ID)
	assert.Equal(t, cluster.Scope{cluster.KindHosts}, codes[0].Scope)
	assert.Equal(t, 7, codes[0].Priority)
	assert.Nil(t, codes[0].UsedAt)

	var stored string

	require.NoError(t, store.db.QueryRowContext(t.Context(),
		`SELECT code_hash FROM cluster_join_code WHERE id = ?`, minted.ID).Scan(&stored))
	assert.NotEqual(t, code, stored, "the code itself must not be in the table")
	assert.Equal(t, hashToken(code), stored)
}

func TestStore_RedeemJoinCode_admitsTheMemberAndBurnsTheCode(t *testing.T) {
	store := namedStore(t, "branch")

	code, _, err := store.CreateJoinCode(t.Context(), cluster.Scope{cluster.KindHosts}, 9, testJoinTTL)
	require.NoError(t, err)

	member, err := store.RedeemJoinCode(t.Context(), code, peerInput("hq"))
	require.NoError(t, err)

	assert.Equal(t, "hq", member.Name)
	assert.True(t, member.Paired())

	_, err = store.RedeemJoinCode(t.Context(), code, peerInput("other"))
	require.ErrorIs(t, err, ErrJoinCode, "a code must be good for exactly one pairing")
}

// The invitation is the grant. A peer that asks to join does not get to say
// what it may read or where it sits in the priority order.
func TestStore_RedeemJoinCode_takesScopeAndPriorityFromTheInvitation(t *testing.T) {
	store := namedStore(t, "branch")

	code, _, err := store.CreateJoinCode(t.Context(), cluster.Scope{cluster.KindHosts}, 9, testJoinTTL)
	require.NoError(t, err)

	asking := peerInput("hq")
	asking.Scope = ptr(cluster.FullScope())
	asking.Priority = 1000

	member, err := store.RedeemJoinCode(t.Context(), code, asking)
	require.NoError(t, err)

	assert.Equal(t, cluster.Scope{cluster.KindHosts}, member.Scope)
	assert.Equal(t, 9, member.Priority)
}

func TestStore_RedeemJoinCode_refusesAnExpiredCode(t *testing.T) {
	store := namedStore(t, "branch")

	code, minted, err := store.CreateJoinCode(t.Context(), cluster.FullScope(), 0, testJoinTTL)
	require.NoError(t, err)

	_, err = store.db.ExecContext(t.Context(),
		`UPDATE cluster_join_code SET expires_at = ? WHERE id = ?`,
		formatTime(nowUTC().Add(-time.Hour)), minted.ID)
	require.NoError(t, err)

	_, err = store.RedeemJoinCode(t.Context(), code, peerInput("hq"))

	require.ErrorIs(t, err, ErrJoinCode)
}

func TestStore_RedeemJoinCode_refusesACodeNobodyMinted(t *testing.T) {
	store := namedStore(t, "branch")

	_, err := store.RedeemJoinCode(t.Context(), "not-a-code", peerInput("hq"))

	require.ErrorIs(t, err, ErrJoinCode)
}

// Burning the code and writing the member are one transaction. A pairing that
// fails on a name collision has to leave an invitation the operator can retry
// with, or every retry needs a new code minted on the other site.
func TestStore_RedeemJoinCode_doesNotSpendTheCodeWhenTheMemberCannotBeWritten(t *testing.T) {
	store := namedStore(t, "branch")

	_, err := store.CreateClusterMember(t.Context(), peerInput("hq"))
	require.NoError(t, err)

	code, _, err := store.CreateJoinCode(t.Context(), cluster.FullScope(), 0, testJoinTTL)
	require.NoError(t, err)

	_, err = store.RedeemJoinCode(t.Context(), code, peerInput("hq"))
	require.ErrorIs(t, err, ErrMemberExists)

	codes, err := store.JoinCodes(t.Context())
	require.NoError(t, err)
	require.Len(t, codes, 1)
	assert.Nil(t, codes[0].UsedAt, "a failed pairing must not burn the invitation")

	require.NoError(t, store.DeleteClusterMember(t.Context(), mustMember(t, store, "hq").ID))

	_, err = store.RedeemJoinCode(t.Context(), code, peerInput("hq"))
	assert.NoError(t, err, "the same code must still work once the collision is gone")
}

func TestStore_RedeemJoinCode_refusesAPeerThatNamedNoAddress(t *testing.T) {
	store := namedStore(t, "branch")

	code, _, err := store.CreateJoinCode(t.Context(), cluster.FullScope(), 0, testJoinTTL)
	require.NoError(t, err)

	asking := peerInput("hq")
	asking.URL = ""

	_, err = store.RedeemJoinCode(t.Context(), code, asking)
	require.ErrorIs(t, err, ErrMemberURL)

	codes, err := store.JoinCodes(t.Context())
	require.NoError(t, err)
	assert.Nil(t, codes[0].UsedAt, "a malformed request must not cost the operator a code")
}

func TestStore_ClusterPeerByToken_resolvesTheCredentialItIssued(t *testing.T) {
	store := namedStore(t, "branch")

	input := peerInput("hq")
	input.InboundToken = ptr("the-token-hq-presents")

	created, err := store.CreateClusterMember(t.Context(), input)
	require.NoError(t, err)

	member, err := store.ClusterPeerByToken(t.Context(), "the-token-hq-presents")
	require.NoError(t, err)

	assert.Equal(t, created.ID, member.ID)
}

func TestStore_ClusterPeerByToken_refusesAnUnknownOrEmptyCredential(t *testing.T) {
	store := namedStore(t, "branch")

	_, err := store.ClusterPeerByToken(t.Context(), "guessed")
	require.ErrorIs(t, err, ErrMemberNotFound)

	_, err = store.ClusterPeerByToken(t.Context(), "")
	require.ErrorIs(t, err, ErrMemberNotFound)
}

// A member with no inbound credential must be reachable by nothing. An absent
// Authorization header is the credential an attacker gets for free, so "no
// token" has to be stored as a value no digest can equal - not as the digest of
// an empty string, which is a perfectly ordinary sha256 that an empty header
// hashes straight to.
func TestStore_ClusterPeerByToken_storesNoDigestAtAllForAHalfPairedMember(t *testing.T) {
	store := namedStore(t, "branch")

	for name, absent := range map[string]*string{"nil": nil, "empty": ptr("")} {
		input := peerInput(name)
		input.InboundToken = absent

		created, err := store.CreateClusterMember(t.Context(), input)
		require.NoError(t, err)
		require.False(t, created.HasInboundToken)
		require.False(t, created.Paired())

		var stored string

		require.NoError(t, store.db.QueryRowContext(t.Context(),
			`SELECT token_hash FROM cluster_member WHERE id = ?`, created.ID).Scan(&stored))
		assert.Empty(t, stored, "%s inbound token must store no digest", name)
		assert.NotEqual(t, hashToken(""), stored,
			"the digest of an empty string is what an empty header hashes to")
	}
}

// The lookup refuses an empty credential outright as well, so the two guards
// hold independently rather than only together.
//
// The digest is written with sql because no caller can produce this row today.
// It is what a future path storing the digest of an empty token would leave
// behind, and the point is that even then an empty header gets nowhere.
func TestStore_ClusterPeerByToken_refusesAnEmptyCredentialBeforeLookingItUp(t *testing.T) {
	store := namedStore(t, "branch")

	created, err := store.CreateClusterMember(t.Context(), peerInput("hq"))
	require.NoError(t, err)

	_, err = store.db.ExecContext(t.Context(),
		`UPDATE cluster_member SET token_hash = ? WHERE id = ?`, hashToken(""), created.ID)
	require.NoError(t, err)

	for _, presented := range []string{"", " "} {
		_, err := store.ClusterPeerByToken(t.Context(), presented)

		require.ErrorIs(t, err, ErrMemberNotFound, "credential %q should resolve to nothing", presented)
	}
}

// Disabling a member has to take its access away, or it is a label rather than
// a revocation.
func TestStore_ClusterPeerByToken_refusesADisabledMember(t *testing.T) {
	store := namedStore(t, "branch")

	input := peerInput("hq")
	input.InboundToken = ptr("the-token-hq-presents")

	created, err := store.CreateClusterMember(t.Context(), input)
	require.NoError(t, err)

	disabled := input
	disabled.Enabled = false
	_, err = store.UpdateClusterMember(t.Context(), created.ID, disabled)
	require.NoError(t, err)

	_, err = store.ClusterPeerByToken(t.Context(), "the-token-hq-presents")

	require.ErrorIs(t, err, ErrMemberNotFound)
}

func TestStore_ClusterMemberToken_returnsWhatThisInstanceMustReplay(t *testing.T) {
	store := namedStore(t, "hq")

	input := peerInput("branch")
	input.OutboundToken = ptr("the-token-we-present")

	created, err := store.CreateClusterMember(t.Context(), input)
	require.NoError(t, err)

	token, err := store.ClusterMemberToken(t.Context(), created.ID)
	require.NoError(t, err)

	assert.Equal(t, "the-token-we-present", token)
}

// The outbound credential has to be replayable, so it is encrypted. The inbound
// one never has to be, so it is hashed and is not recoverable at all.
func TestStore_ClusterMemberToken_isEncryptedAtRestWhileTheInboundOneIsNot(t *testing.T) {
	store := namedStore(t, "hq")

	input := peerInput("branch")
	input.OutboundToken = ptr("the-token-we-present")
	input.InboundToken = ptr("the-token-they-present")

	created, err := store.CreateClusterMember(t.Context(), input)
	require.NoError(t, err)

	var outbound, inbound string

	require.NoError(t, store.db.QueryRowContext(t.Context(),
		`SELECT token_enc, token_hash FROM cluster_member WHERE id = ?`, created.ID).
		Scan(&outbound, &inbound))

	assert.NotContains(t, outbound, "the-token-we-present")
	assert.Contains(t, outbound, sealedPrefix)
	assert.Equal(t, hashToken("the-token-they-present"), inbound)
	assert.NotContains(t, inbound, "the-token-they-present")
}

func TestStore_ClusterMemberToken_saysSoWhenThereIsNothingToPresent(t *testing.T) {
	store := namedStore(t, "hq")

	self, err := store.ClusterSelf(t.Context())
	require.NoError(t, err)

	_, err = store.ClusterMemberToken(t.Context(), self.ID)

	require.ErrorIs(t, err, ErrNoMemberToken)
}

func TestStore_UpdateClusterMember_keepsBothTokensWhenNeitherIsGiven(t *testing.T) {
	store := namedStore(t, "hq")

	input := peerInput("branch")
	input.OutboundToken = ptr("the-token-we-present")
	input.InboundToken = ptr("the-token-they-present")

	created, err := store.CreateClusterMember(t.Context(), input)
	require.NoError(t, err)

	narrowed := MemberInput{
		Name:    "branch",
		URL:     created.URL,
		Scope:   ptr(cluster.Scope{cluster.KindHosts}),
		Enabled: true,
	}

	updated, err := store.UpdateClusterMember(t.Context(), created.ID, narrowed)
	require.NoError(t, err)

	assert.Equal(t, cluster.Scope{cluster.KindHosts}, updated.Scope)
	assert.True(t, updated.Paired())

	token, err := store.ClusterMemberToken(t.Context(), created.ID)
	require.NoError(t, err)
	assert.Equal(t, "the-token-we-present", token)

	_, err = store.ClusterPeerByToken(t.Context(), "the-token-they-present")
	assert.NoError(t, err)
}

func TestStore_UpdateClusterMember_keepsTheStoredScopeWhenNoneIsGiven(t *testing.T) {
	store := namedStore(t, "hq")

	input := peerInput("branch")
	input.Scope = ptr(cluster.Scope{cluster.KindCNAMERecords})

	created, err := store.CreateClusterMember(t.Context(), input)
	require.NoError(t, err)

	updated, err := store.UpdateClusterMember(t.Context(), created.ID, MemberInput{
		Name:    "branch",
		URL:     created.URL,
		Enabled: true,
	})
	require.NoError(t, err)

	assert.Equal(t, cluster.Scope{cluster.KindCNAMERecords}, updated.Scope)
}

func TestStore_ClusterMember_refusesAScopeThisBuildDoesNotKnow(t *testing.T) {
	store := namedStore(t, "hq")

	input := peerInput("branch")
	input.Scope = ptr(cluster.Scope{"regex"})

	_, err := store.CreateClusterMember(t.Context(), input)

	require.ErrorIs(t, err, ErrInvalidKind)
}

func TestStore_PurgeExpiredJoinCodes_dropsSpentAndExpiredCodesOnly(t *testing.T) {
	store := namedStore(t, "branch")

	spent, _, err := store.CreateJoinCode(t.Context(), cluster.FullScope(), 0, testJoinTTL)
	require.NoError(t, err)
	_, err = store.RedeemJoinCode(t.Context(), spent, peerInput("hq"))
	require.NoError(t, err)

	_, stale, err := store.CreateJoinCode(t.Context(), cluster.FullScope(), 0, testJoinTTL)
	require.NoError(t, err)
	_, err = store.db.ExecContext(t.Context(),
		`UPDATE cluster_join_code SET expires_at = ? WHERE id = ?`,
		formatTime(nowUTC().Add(-time.Hour)), stale.ID)
	require.NoError(t, err)

	_, live, err := store.CreateJoinCode(t.Context(), cluster.FullScope(), 0, testJoinTTL)
	require.NoError(t, err)

	purged, err := store.PurgeExpiredJoinCodes(t.Context())
	require.NoError(t, err)
	assert.Equal(t, int64(2), purged)

	codes, err := store.JoinCodes(t.Context())
	require.NoError(t, err)
	require.Len(t, codes, 1)
	assert.Equal(t, live.ID, codes[0].ID)
}

func TestStore_DeleteJoinCode_cancelsAnInvitation(t *testing.T) {
	store := namedStore(t, "branch")

	code, minted, err := store.CreateJoinCode(t.Context(), cluster.FullScope(), 0, testJoinTTL)
	require.NoError(t, err)

	require.NoError(t, store.DeleteJoinCode(t.Context(), minted.ID))
	require.ErrorIs(t, store.DeleteJoinCode(t.Context(), minted.ID), ErrJoinCodeNotFound)

	_, err = store.RedeemJoinCode(t.Context(), code, peerInput("hq"))
	assert.ErrorIs(t, err, ErrJoinCode, "a cancelled invitation must stop working")
}

func TestMintClusterToken_isUnguessableAndDistinct(t *testing.T) {
	first, err := MintClusterToken()
	require.NoError(t, err)
	second, err := MintClusterToken()
	require.NoError(t, err)

	assert.NotEqual(t, first, second)
	// 32 bytes, base64url without padding.
	assert.Len(t, first, 43)
}

func peerInput(name string) MemberInput {
	outbound := "outbound-" + name
	inbound := "inbound-" + name

	return MemberInput{
		Name:          name,
		URL:           "http://" + name + ".test:8080",
		OutboundToken: &outbound,
		InboundToken:  &inbound,
		Scope:         ptr(cluster.FullScope()),
		Enabled:       true,
	}
}

func mustMember(t *testing.T, store *Store, name string) Member {
	t.Helper()

	members, err := store.ClusterMembers(t.Context())
	require.NoError(t, err)

	for _, member := range members {
		if member.Name == name {
			return member
		}
	}

	t.Fatalf("no cluster member named %q", name)

	return Member{}
}
