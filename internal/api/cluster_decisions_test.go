package api

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lovelaze/nebula-sync/internal/cluster"
)

// tiedAPI is hq and a paired branch at the same priority, both claiming app.lan.
func tiedAPI(t *testing.T) *testAPI {
	t.Helper()

	api := consoleAPI(t)
	api.admitPeer(t, cluster.FullScope())

	require.NoError(t, api.store.AddClusterRecord(t.Context(), cluster.KindHosts, "10.0.0.10 app.lan"))

	branch := peerMember(t, api, "branch")
	require.NoError(t, api.store.SaveClusterContribution(t.Context(), branch.ID, cluster.KindHosts, 1,
		[]string{"10.0.0.20 app.lan"}))

	return api
}

func pending(t *testing.T, api *testAPI) pendingResponse {
	t.Helper()

	return decodeBody[pendingResponse](t, api.do(t, http.MethodGet, "/api/v1/cluster/pending", nil))
}

// A tie waits for an answer, the answer settles it the same way in every view, and undoing it asks again.
func TestAPI_aTieWaitsForAnAdministratorAndTheAnswerSettlesIt(t *testing.T) {
	api := tiedAPI(t)

	waiting := pending(t, api)
	require.Len(t, waiting.Ties, 1)
	assert.Equal(t, "app.lan", waiting.Ties[0].Name)
	assert.Equal(t, "hq", waiting.Ties[0].Winner, "until it is answered the tie keeps this site's own")

	resp := api.do(t, http.MethodPut, "/api/v1/cluster/decisions",
		decisionRequest{Kind: cluster.KindHosts, Name: "app.lan", Member: "branch"})
	require.Equal(t, http.StatusNoContent, resp.Code, resp.Body.String())

	assert.Empty(t, pending(t, api).Ties)

	conflicts := decodeBody[[]conflictResponse](t, api.do(t, http.MethodGet, "/api/v1/cluster/conflicts", nil))
	require.Len(t, conflicts, 1)
	assert.Equal(t, "branch", conflicts[0].Winner)
	assert.True(t, conflicts[0].Tie)
	assert.True(t, conflicts[0].Decided)

	query := url.Values{"kind": {"hosts"}, "name": {"app.lan"}}.Encode()
	resp = api.do(t, http.MethodDelete, "/api/v1/cluster/decisions?"+query, nil)
	require.Equal(t, http.StatusNoContent, resp.Code, resp.Body.String())

	assert.Len(t, pending(t, api).Ties, 1)
}

// A conflict a higher priority decides is not a question anybody has to answer.
func TestAPI_aConflictBetweenUnequalPrioritiesIsNotPending(t *testing.T) {
	api := tiedAPI(t)

	branch := peerMember(t, api, "branch")
	resp := api.do(t, http.MethodPut, "/api/v1/cluster/members/"+itoa(branch.ID),
		memberRequest{Name: "branch", URL: branch.URL, Priority: ptr(9)})
	require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())

	assert.Empty(t, pending(t, api).Ties)

	conflicts := decodeBody[[]conflictResponse](t, api.do(t, http.MethodGet, "/api/v1/cluster/conflicts", nil))
	require.Len(t, conflicts, 1)
	assert.False(t, conflicts[0].Tie)
}

func TestAPI_aDecisionMustNameAMemberThatExists(t *testing.T) {
	api := tiedAPI(t)

	resp := api.do(t, http.MethodPut, "/api/v1/cluster/decisions",
		decisionRequest{Kind: cluster.KindHosts, Name: "app.lan", Member: "nobody"})
	assert.Equal(t, http.StatusBadRequest, resp.Code)

	resp = api.do(t, http.MethodDelete, "/api/v1/cluster/decisions?kind=hosts&name=never.decided", nil)
	assert.Equal(t, http.StatusNotFound, resp.Code)
}

// A hand-added record asks until it is adopted or dismissed, and either answer ends the question.
func TestAPI_aLocalRecordWaitsUntilItIsAdoptedOrDismissed(t *testing.T) {
	api := consoleAPI(t)

	require.NoError(t, api.store.SaveClusterLocalRecords(t.Context(), cluster.KindHosts,
		[]string{"192.168.1.5 printer.lan", "192.168.1.6 tv.lan"}))

	waiting := pending(t, api)
	require.Len(t, waiting.Local, 2)
	assert.False(t, waiting.Local[0].FirstSeenAt.IsZero())

	resp := api.do(t, http.MethodPost, "/api/v1/cluster/records",
		recordRequest{Kind: cluster.KindHosts, Value: "192.168.1.5 printer.lan"})
	require.Equal(t, http.StatusCreated, resp.Code, resp.Body.String())

	resp = api.do(t, http.MethodPost, "/api/v1/cluster/pending/dismiss",
		recordRequest{Kind: cluster.KindHosts, Value: "192.168.1.6 tv.lan"})
	require.Equal(t, http.StatusNoContent, resp.Code, resp.Body.String())

	assert.Empty(t, pending(t, api).Local, "adopted is owned now, dismissed stops asking")

	resp = api.do(t, http.MethodPost, "/api/v1/cluster/pending/dismiss",
		recordRequest{Kind: cluster.KindHosts, Value: "192.168.1.7 gone.lan"})
	assert.Equal(t, http.StatusNotFound, resp.Code)
}

func TestAPI_aViewerSeesWhatIsPendingButCannotAnswerIt(t *testing.T) {
	api := tiedAPI(t)
	api.addViewer(t)

	resp := api.do(t, http.MethodPost, "/api/v1/auth/login",
		credentials{Username: "viewer", Password: viewerPassword})
	require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())

	assert.Len(t, pending(t, api).Ties, 1)
	assert.Equal(t, http.StatusForbidden, api.do(t, http.MethodPut, "/api/v1/cluster/decisions",
		decisionRequest{Kind: cluster.KindHosts, Name: "app.lan", Member: "branch"}).Code)
	assert.Equal(t, http.StatusForbidden, api.do(t, http.MethodPost, "/api/v1/cluster/pending/dismiss",
		recordRequest{Kind: cluster.KindHosts, Value: "x"}).Code)
}
