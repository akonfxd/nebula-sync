package api

import (
	"errors"
	"fmt"
	"time"

	"github.com/lovelaze/nebula-sync/internal/cluster"
	"github.com/lovelaze/nebula-sync/internal/config"
	"github.com/lovelaze/nebula-sync/internal/peer"
	"github.com/lovelaze/nebula-sync/internal/store"
	"github.com/lovelaze/nebula-sync/internal/sync"
	"github.com/lovelaze/nebula-sync/internal/sync/filter"
)

const (
	filterNone    = "none"
	filterInclude = "include"
	filterExclude = "exclude"
)

var (
	errUnknownGravityTable = errors.New("unknown gravity table")
	errUnknownSection      = errors.New("unknown configuration section")
	errUnknownFilter       = errors.New("filter must be none, include or exclude")
)

type userResponse struct {
	ID          int64      `json:"id"`
	Username    string     `json:"username"`
	Role        string     `json:"role"`
	CreatedAt   time.Time  `json:"createdAt"`
	LastLoginAt *time.Time `json:"lastLoginAt"`
}

func newUserResponse(user store.User) userResponse {
	return userResponse{
		ID:          user.ID,
		Username:    user.Username,
		Role:        user.Role,
		CreatedAt:   user.CreatedAt,
		LastLoginAt: user.LastLoginAt,
	}
}

type instanceResponse struct {
	ID          int64     `json:"id"`
	Role        string    `json:"role"`
	Name        string    `json:"name"`
	URL         string    `json:"url"`
	HasPassword bool      `json:"hasPassword"`
	Enabled     bool      `json:"enabled"`
	ProfileID   *int64    `json:"profileId"`
	Position    int       `json:"position"`
	UpdatedAt   time.Time `json:"updatedAt"`
}

// newInstanceResponse deliberately has nowhere to put a password: the stored
// credential must never travel back to a browser.
func newInstanceResponse(instance store.Instance) instanceResponse {
	return instanceResponse{
		ID:          instance.ID,
		Role:        instance.Role,
		Name:        instance.Name,
		URL:         instance.URL,
		HasPassword: instance.HasPassword,
		Enabled:     instance.Enabled,
		ProfileID:   instance.ProfileID,
		Position:    instance.Position,
		UpdatedAt:   instance.UpdatedAt,
	}
}

type instanceRequest struct {
	Role      string  `json:"role"`
	Name      string  `json:"name"`
	URL       string  `json:"url"`
	Password  *string `json:"password"`
	Enabled   *bool   `json:"enabled"`
	ProfileID *int64  `json:"profileId"`
	Position  *int    `json:"position"`
}

func (r instanceRequest) input() store.InstanceInput {
	input := store.InstanceInput{
		Role:      r.Role,
		Name:      r.Name,
		URL:       r.URL,
		Password:  r.Password,
		Enabled:   true,
		ProfileID: r.ProfileID,
	}

	if r.Enabled != nil {
		input.Enabled = *r.Enabled
	}

	if r.Position != nil {
		input.Position = *r.Position
	}

	return input
}

type sectionPayload struct {
	Enabled bool     `json:"enabled"`
	Filter  string   `json:"filter"`
	Keys    []string `json:"keys"`
}

type profileResponse struct {
	ID         int64                     `json:"id"`
	Name       string                    `json:"name"`
	Default    bool                      `json:"default"`
	InUse      int                       `json:"inUse"`
	FullSync   bool                      `json:"fullSync"`
	RunGravity bool                      `json:"runGravity"`
	Gravity    map[string]bool           `json:"gravity"`
	Sections   map[string]sectionPayload `json:"sections"`
}

func newProfileResponse(record store.ProfileRecord) profileResponse {
	return profileResponse{
		ID:         record.ID,
		Name:       record.Profile.Name,
		Default:    record.Default,
		InUse:      record.InUse,
		FullSync:   record.Profile.FullSync,
		RunGravity: record.Profile.RunGravity,
		Gravity:    gravityPayload(record.Profile.GravitySettings),
		Sections:   sectionsPayload(record.Profile.ConfigSettings),
	}
}

type profileRequest struct {
	Name       string                    `json:"name"`
	FullSync   bool                      `json:"fullSync"`
	RunGravity bool                      `json:"runGravity"`
	Gravity    map[string]bool           `json:"gravity"`
	Sections   map[string]sectionPayload `json:"sections"`
}

func (r profileRequest) profile() (*config.Profile, error) {
	gravity, err := gravitySettings(r.Gravity)
	if err != nil {
		return nil, err
	}

	sections, err := configSettings(r.Sections)
	if err != nil {
		return nil, err
	}

	return &config.Profile{
		Name:            r.Name,
		FullSync:        r.FullSync,
		RunGravity:      r.RunGravity,
		GravitySettings: gravity,
		ConfigSettings:  sections,
	}, nil
}

func gravityPayload(settings *config.GravitySettings) map[string]bool {
	if settings == nil {
		settings = &config.GravitySettings{}
	}

	payload := map[string]bool{}
	for table, value := range settings.Tables() {
		payload[table] = *value
	}

	return payload
}

func gravitySettings(payload map[string]bool) (*config.GravitySettings, error) {
	settings := config.GravitySettings{}
	tables := settings.Tables()

	for table, value := range payload {
		field, found := tables[table]
		if !found {
			return nil, fmt.Errorf("%w: %s", errUnknownGravityTable, table)
		}

		*field = value
	}

	return &settings, nil
}

func sectionsPayload(settings *config.ConfigSettings) map[string]sectionPayload {
	if settings == nil {
		settings = &config.ConfigSettings{}
	}

	payload := map[string]sectionPayload{}

	for _, section := range settings.Fields() {
		payload[section.Name] = newSectionPayload(*section.Value)
	}

	return payload
}

func newSectionPayload(setting *config.ConfigSetting) sectionPayload {
	payload := sectionPayload{Filter: filterNone, Keys: []string{}}
	if setting == nil {
		return payload
	}

	payload.Enabled = setting.Enabled

	if setting.Filter == nil || len(setting.Filter.Keys) == 0 {
		return payload
	}

	payload.Keys = setting.Filter.Keys

	switch setting.Filter.Type {
	case filter.Include:
		payload.Filter = filterInclude
	case filter.Exclude:
		payload.Filter = filterExclude
	}

	return payload
}

func configSettings(payload map[string]sectionPayload) (*config.ConfigSettings, error) {
	settings := config.ConfigSettings{}
	fields := map[string]**config.ConfigSetting{}

	for _, section := range settings.Fields() {
		*section.Value = config.NewConfigSetting(false, nil, nil)
		fields[section.Name] = section.Value
	}

	for name, section := range payload {
		field, found := fields[name]
		if !found {
			return nil, fmt.Errorf("%w: %s", errUnknownSection, name)
		}

		setting, err := configSetting(name, section)
		if err != nil {
			return nil, err
		}

		*field = setting
	}

	return &settings, nil
}

func configSetting(name string, section sectionPayload) (*config.ConfigSetting, error) {
	if section.Enabled && !config.SectionSyncable(name) {
		return nil, fmt.Errorf("section %s cannot be synced: %s", name, sectionReason(name))
	}

	switch {
	case len(section.Keys) == 0:
		return config.NewConfigSetting(section.Enabled, nil, nil), nil
	case section.Filter == filterInclude:
		return config.NewConfigSetting(section.Enabled, section.Keys, nil), nil
	case section.Filter == filterExclude:
		return config.NewConfigSetting(section.Enabled, nil, section.Keys), nil
	case section.Filter == filterNone || section.Filter == "":
		return config.NewConfigSetting(section.Enabled, nil, nil), nil
	default:
		return nil, errUnknownFilter
	}
}

func sectionReason(name string) string {
	for _, section := range config.Sections() {
		if section.Name == name {
			return section.Reason
		}
	}

	return ""
}

type replicaOutcome struct {
	Target   string `json:"target"`
	Profile  string `json:"profile"`
	Mode     string `json:"mode"`
	Duration int64  `json:"durationMs"`
	Error    string `json:"error,omitempty"`
}

type outcomeResponse struct {
	Timestamp time.Time        `json:"timestamp"`
	Success   bool             `json:"success"`
	Mode      string           `json:"mode"`
	Duration  int64            `json:"durationMs"`
	Error     string           `json:"error,omitempty"`
	Replicas  []replicaOutcome `json:"replicas"`
}

func newOutcomeResponse(outcome sync.Outcome) outcomeResponse {
	response := outcomeResponse{
		Timestamp: outcome.Timestamp,
		Success:   outcome.Success,
		Mode:      outcome.Mode,
		Duration:  outcome.Duration.Milliseconds(),
		Replicas:  make([]replicaOutcome, 0, len(outcome.Replicas)),
	}

	if outcome.Err != nil {
		response.Error = outcome.Err.Error()
	}

	for _, replica := range outcome.Replicas {
		response.Replicas = append(response.Replicas, replicaOutcome{
			Target:   replica.Target,
			Profile:  replica.Profile,
			Mode:     replica.Mode,
			Duration: replica.Duration.Milliseconds(),
			Error:    errorText(replica.Err),
		})
	}

	return response
}

type runResponse struct {
	ID         int64            `json:"id"`
	StartedAt  time.Time        `json:"startedAt"`
	FinishedAt time.Time        `json:"finishedAt"`
	Duration   int64            `json:"durationMs"`
	Mode       string           `json:"mode"`
	Source     string           `json:"source"`
	Success    bool             `json:"success"`
	Error      string           `json:"error,omitempty"`
	Replicas   []replicaOutcome `json:"replicas"`
}

func newRunResponse(run store.Run) runResponse {
	response := runResponse{
		ID:         run.ID,
		StartedAt:  run.StartedAt,
		FinishedAt: run.FinishedAt,
		Duration:   run.Duration.Milliseconds(),
		Mode:       run.Mode,
		Source:     run.Source,
		Success:    run.Success,
		Error:      run.Error,
		Replicas:   make([]replicaOutcome, 0, len(run.Replicas)),
	}

	for _, replica := range run.Replicas {
		response.Replicas = append(response.Replicas, replicaOutcome{
			Target:   replica.Target,
			Profile:  replica.Profile,
			Mode:     replica.Mode,
			Duration: replica.Duration.Milliseconds(),
			Error:    replica.Error,
		})
	}

	return response
}

func errorText(err error) string {
	if err == nil {
		return ""
	}

	return err.Error()
}

type clusterSelfResponse struct {
	// Configured is false on an instance that has not been named in a cluster.
	// A single site install never names itself, so the console shows the
	// cluster as off rather than as broken.
	Configured bool   `json:"configured"`
	Name       string `json:"name"`
	URL        string `json:"url"`
	Generation int64  `json:"generation"`
}

func newClusterSelfResponse(self store.Member) clusterSelfResponse {
	return clusterSelfResponse{
		Configured: true,
		Name:       self.Name,
		URL:        self.URL,
		Generation: self.Generation,
	}
}

type clusterSelfRequest struct {
	Name string `json:"name"`
	URL  string `json:"url"`
}

// memberResponse has nowhere to put either credential, the same way
// instanceResponse has nowhere to put a password. One of the two could not be
// shown even if there were a field for it: only its digest was stored.
type memberResponse struct {
	ID    int64         `json:"id"`
	Name  string        `json:"name"`
	URL   string        `json:"url"`
	Scope cluster.Scope `json:"scope"`
	// Accept is what this instance takes from the member, the half of the
	// profile the member itself has no say in and cannot see.
	Accept cluster.Scope `json:"accept"`
	// Paired reports credentials in both directions. Polling the peer and being
	// polled by it are separate grants, and half of a pair is not a cluster.
	Paired      bool `json:"paired"`
	CanPoll     bool `json:"canPoll"`
	CanBePolled bool `json:"canBePolled"`
	IsSelf      bool `json:"isSelf"`
	Enabled     bool `json:"enabled"`
	// Stale is computed against the configured threshold at the moment of the
	// request, never stored: shortening the threshold has to show at once.
	Stale bool `json:"stale"`
	// Unreachable is the last poll failing, which is known at once, unlike Stale.
	Unreachable  bool       `json:"unreachable"`
	PollError    string     `json:"pollError"`
	PollFailedAt *time.Time `json:"pollFailedAt"`
	Priority     int        `json:"priority"`
	Generation   int64      `json:"generation"`
	LastSeenAt   *time.Time `json:"lastSeenAt"`
	UpdatedAt    time.Time  `json:"updatedAt"`
}

func newMemberResponse(member store.Member, staleAfter time.Duration) memberResponse {
	return memberResponse{
		ID:           member.ID,
		Name:         member.Name,
		URL:          member.URL,
		Scope:        member.Scope,
		Accept:       member.Accept,
		Paired:       member.Paired(),
		CanPoll:      member.HasOutboundToken,
		CanBePolled:  member.HasInboundToken,
		IsSelf:       member.IsSelf,
		Enabled:      member.Enabled,
		Stale:        memberIsStale(member, staleAfter, time.Now().UTC()),
		Unreachable:  memberIsUnreachable(member),
		PollError:    member.PollError,
		PollFailedAt: member.PollFailedAt,
		Priority:     member.Priority,
		Generation:   member.Generation,
		LastSeenAt:   member.LastSeenAt,
		UpdatedAt:    member.UpdatedAt,
	}
}

// memberIsUnreachable reports a polled member whose last poll failed; a disabled one is not polled.
func memberIsUnreachable(member store.Member) bool {
	return !member.IsSelf && member.Enabled && member.PollError != ""
}

// memberIsStale reports a member that has not answered for longer than the
// threshold.
func memberIsStale(member store.Member, staleAfter time.Duration, now time.Time) bool {
	if member.IsSelf || !member.Enabled || !member.HasOutboundToken {
		return false
	}

	since := member.CreatedAt
	if member.LastSeenAt != nil {
		since = *member.LastSeenAt
	}

	return now.Sub(since) > staleAfter
}

// clusterSettingsResponse is the Advanced tab's own configuration.
type clusterSettingsResponse struct {
	StaleAfterMinutes int `json:"staleAfterMinutes"`
}

type clusterSettingsRequest struct {
	StaleAfterMinutes *int `json:"staleAfterMinutes"`
}

// recordRequest names one record this instance owns.
type recordRequest struct {
	Kind  cluster.Kind `json:"kind"`
	Value string       `json:"value"`
}

// clusterRecordsResponse is what this instance publishes, by kind. Every known
// kind is present, so a console never has to tell "none" from "not asked".
type clusterRecordsResponse struct {
	Records map[cluster.Kind][]string `json:"records"`
}

// primaryRecord is one record as it is on the primary right now. Owned says
// the cluster publishes it; the rest are what the import offers to adopt.
type primaryRecord struct {
	Value string `json:"value"`
	Owned bool   `json:"owned"`
}

type primaryRecordsResponse struct {
	Records map[cluster.Kind][]primaryRecord `json:"records"`
}

// importedRecordsResponse reports what an import took. Skipped is a record the
// cluster already owns, which is the normal answer to importing twice.
type importedRecordsResponse struct {
	Imported int `json:"imported"`
	Skipped  int `json:"skipped"`
}

// conflictResponse is one name two members both claim. It is recomputed from
// the stored contributions on every request rather than persisted: Merge is a
// pure function, so the answer cannot drift from what the next apply will do.
type conflictResponse struct {
	Kind    cluster.Kind `json:"kind"`
	Name    string       `json:"name"`
	Winner  string       `json:"winner"`
	Loser   string       `json:"loser"`
	Kept    string       `json:"kept"`
	Dropped string       `json:"dropped"`
	// Tie is two equal priorities, which an administrator settles; Decided is one they have.
	Tie     bool `json:"tie"`
	Decided bool `json:"decided"`
}

func newConflictResponse(conflict cluster.Conflict) conflictResponse {
	return conflictResponse{
		Kind:    conflict.Kind,
		Name:    conflict.Name,
		Winner:  conflict.Winner,
		Loser:   conflict.Loser,
		Kept:    conflict.Kept,
		Dropped: conflict.Dropped,
		Tie:     conflict.Tie,
		Decided: conflict.Decided,
	}
}

// pendingResponse is what is waiting on an administrator: undecided ties and records nobody put there.
type pendingResponse struct {
	Ties  []conflictResponse    `json:"ties"`
	Local []localRecordResponse `json:"local"`
}

type localRecordResponse struct {
	Kind        cluster.Kind `json:"kind"`
	Value       string       `json:"value"`
	FirstSeenAt time.Time    `json:"firstSeenAt"`
}

// decisionRequest settles one tie by naming the member to keep the name.
type decisionRequest struct {
	Kind   cluster.Kind `json:"kind"`
	Name   string       `json:"name"`
	Member string       `json:"member"`
}

type memberRequest struct {
	Name     string         `json:"name"`
	URL      string         `json:"url"`
	Scope    *cluster.Scope `json:"scope"`
	Accept   *cluster.Scope `json:"accept"`
	Enabled  *bool          `json:"enabled"`
	Priority *int           `json:"priority"`
}

func (r memberRequest) input(current store.Member) store.MemberInput {
	input := store.MemberInput{
		Name:     r.Name,
		URL:      r.URL,
		Scope:    r.Scope,
		Accept:   r.Accept,
		Enabled:  current.Enabled,
		Priority: current.Priority,
	}

	if r.Enabled != nil {
		input.Enabled = *r.Enabled
	}

	if r.Priority != nil {
		input.Priority = *r.Priority
	}

	return input
}

type joinCodeResponse struct {
	ID        int64         `json:"id"`
	Scope     cluster.Scope `json:"scope"`
	Priority  int           `json:"priority"`
	CreatedAt time.Time     `json:"createdAt"`
	ExpiresAt time.Time     `json:"expiresAt"`
	UsedAt    *time.Time    `json:"usedAt"`
	Expired   bool          `json:"expired"`
}

func newJoinCodeResponse(code store.JoinCode) joinCodeResponse {
	return joinCodeResponse{
		ID:        code.ID,
		Scope:     code.Scope,
		Priority:  code.Priority,
		CreatedAt: code.CreatedAt,
		ExpiresAt: code.ExpiresAt,
		UsedAt:    code.UsedAt,
		Expired:   code.Expired(),
	}
}

// mintedJoinCodeResponse is the only answer that carries a join code. The code
// is not stored in a readable form, so a console that loses this response
// cannot ask for it again and has to mint another.
type mintedJoinCodeResponse struct {
	joinCodeResponse
	Code string `json:"code"`
	// Invite is the code and this site's address in one string, empty while the site has no address.
	Invite string `json:"invite"`
}

type joinCodeRequest struct {
	Scope      *cluster.Scope `json:"scope"`
	Priority   *int           `json:"priority"`
	TTLSeconds *int64         `json:"ttlSeconds"`
}

// peerRequest is the console asking this instance to pair with another, using
// a code the other instance minted. Scope and Priority are what this side
// grants the peer; what the peer grants back rides on the code.
type peerRequest struct {
	URL  string `json:"url"`
	Code string `json:"code"`
	// Invite stands in for URL and Code together, and is refused alongside either.
	Invite   string         `json:"invite"`
	Scope    *cluster.Scope `json:"scope"`
	Priority *int           `json:"priority"`
}

type peerResponse struct {
	Member memberResponse `json:"member"`
	// GrantedScope is what the peer will let this instance read. It is reported
	// rather than stored: the peer can narrow it at any time, and a copy here
	// would quietly go stale.
	GrantedScope cluster.Scope `json:"grantedScope"`
	PeerVersion  string        `json:"peerVersion"`
}

type identityResponse struct {
	Name       string        `json:"name"`
	Version    string        `json:"version"`
	Generation int64         `json:"generation"`
	Scope      cluster.Scope `json:"scope"`
}

// fleetResponse is one dashboard across the cluster. Configured is false on an
// instance that has never been named, the same way clusterSelfResponse is.
type fleetResponse struct {
	Configured bool                `json:"configured"`
	Sites      []fleetSiteResponse `json:"sites"`
}

// fleetSiteResponse is one site. This one is read at the moment of the request;
// every other is whatever it last said about itself, kept when it goes quiet.
type fleetSiteResponse struct {
	MemberID int64  `json:"memberId"`
	Name     string `json:"name"`
	URL      string `json:"url"`
	IsSelf   bool   `json:"isSelf"`
	Enabled  bool   `json:"enabled"`
	Paired   bool   `json:"paired"`
	Stale    bool   `json:"stale"`
	// Unreachable is this site's last poll of that one failing, never set on this site.
	Unreachable  bool       `json:"unreachable"`
	PollError    string     `json:"pollError"`
	PollFailedAt *time.Time `json:"pollFailedAt"`
	// Version is what the site reported, empty on a peer that has not answered.
	Version    string `json:"version"`
	Generation int64  `json:"generation"`
	// Peers is how many other sites that one polls, which is how a mesh shows up as a mesh.
	Peers     int                  `json:"peers"`
	Published map[cluster.Kind]int `json:"published"`
	Run       *fleetRunResponse    `json:"run"`
	// ReportedAt is when the status arrived. Null on this site, read now, and
	// on a peer that has never answered.
	ReportedAt *time.Time `json:"reportedAt"`
}

// fleetRunResponse is a site's last sync, the only part of a run that crosses
// the cluster: one run, not a history, because this is not a log collector.
type fleetRunResponse struct {
	At         time.Time `json:"at"`
	DurationMs int64     `json:"durationMs"`
	Source     string    `json:"source"`
	Success    bool      `json:"success"`
	Error      string    `json:"error"`
	Replicas   int       `json:"replicas"`
	Failed     int       `json:"failed"`
}

func newSelfSite(member store.Member, status peer.Status) fleetSiteResponse {
	return fleetSiteResponse{
		MemberID:   member.ID,
		Name:       member.Name,
		URL:        member.URL,
		IsSelf:     true,
		Enabled:    member.Enabled,
		Paired:     true,
		Version:    status.Version,
		Generation: status.Generation,
		Peers:      status.Peers,
		Published:  status.Published,
		Run:        newFleetRun(status.Run),
	}
}

// newPeerSite reports a peer that has never answered as a site with no version
// and no run, rather than as a site at version "" that ran at the epoch.
func newPeerSite(
	member store.Member,
	status store.MemberStatus,
	reported bool,
	staleAfter time.Duration,
) fleetSiteResponse {
	site := fleetSiteResponse{
		MemberID:   member.ID,
		Name:       member.Name,
		URL:        member.URL,
		Enabled:    member.Enabled,
		Paired:     member.Paired(),
		Stale:      memberIsStale(member, staleAfter, time.Now().UTC()),
		Generation: member.Generation,
		Published:  map[cluster.Kind]int{},
	}

	if memberIsUnreachable(member) {
		site.Unreachable = true
		site.PollError = member.PollError
		site.PollFailedAt = member.PollFailedAt
	}

	if !reported {
		return site
	}

	site.Version = status.Version
	site.Peers = status.Peers
	site.ReportedAt = &status.ReceivedAt

	if status.Published != nil {
		site.Published = status.Published
	}

	if status.Run != nil {
		site.Run = &fleetRunResponse{
			At:         status.Run.At,
			DurationMs: status.Run.Duration.Milliseconds(),
			Source:     status.Run.Source,
			Success:    status.Run.Success,
			Error:      status.Run.Error,
			Replicas:   status.Run.Replicas,
			Failed:     status.Run.Failed,
		}
	}

	return site
}

func newFleetRun(run *peer.StatusRun) *fleetRunResponse {
	if run == nil {
		return nil
	}

	return &fleetRunResponse{
		At:         run.At,
		DurationMs: run.DurationMs,
		Source:     run.Source,
		Success:    run.Success,
		Error:      run.Error,
		Replicas:   run.Replicas,
		Failed:     run.Failed,
	}
}

// eventResponse is one conflict or drift, with how often the same one came
// back. Occurrences is why a standing conflict is a row that counts up rather
// than a row per run: the history stays readable.
type eventResponse struct {
	ID   int64        `json:"id"`
	Type string       `json:"type"`
	Kind cluster.Kind `json:"kind"`
	Name string       `json:"name"`
	// Winner and Loser are member names on a conflict, and empty on a drift:
	// what a drift lost to is the cluster, not another member.
	Winner      string    `json:"winner"`
	Loser       string    `json:"loser"`
	Kept        string    `json:"kept"`
	Dropped     string    `json:"dropped"`
	Occurrences int64     `json:"occurrences"`
	FirstAt     time.Time `json:"firstAt"`
	LastAt      time.Time `json:"lastAt"`
}

func newEventResponse(event store.Event) eventResponse {
	return eventResponse{
		ID:          event.ID,
		Type:        event.Type,
		Kind:        event.Kind,
		Name:        event.Name,
		Winner:      event.Winner,
		Loser:       event.Loser,
		Kept:        event.Kept,
		Dropped:     event.Dropped,
		Occurrences: event.Occurrences,
		FirstAt:     event.FirstAt,
		LastAt:      event.LastAt,
	}
}
