// Package fleet runs the cluster: it polls every peer, merges, and writes the result to the primary.
package fleet

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"

	"github.com/lovelaze/nebula-sync/internal/cluster"
	"github.com/lovelaze/nebula-sync/internal/config"
	"github.com/lovelaze/nebula-sync/internal/peer"
	"github.com/lovelaze/nebula-sync/internal/pihole"
	"github.com/lovelaze/nebula-sync/internal/pihole/model"
	"github.com/lovelaze/nebula-sync/internal/store"
)

// pollTimeout bounds one peer's answer, per peer rather than per poll.
const pollTimeout = 30 * time.Second

// ErrPrimaryConfig is a primary that did not report the dns section, which stops the apply.
var ErrPrimaryConfig = errors.New("primary did not report its dns configuration")

// Peers is the half of the peer protocol a pull uses.
type Peers interface {
	// Records fetches what a peer publishes, with the credential held for it.
	Records(ctx context.Context, baseURL, token string) (*peer.Records, error)
	// Status fetches how a peer says it is doing, for the fleet dashboard.
	Status(ctx context.Context, baseURL, token string) (*peer.Status, error)
}

// Runner is the cluster side of a sync run. A nil Runner has no cluster and does nothing.
type Runner struct {
	store *store.Store
	peers Peers
}

func New(configStore *store.Store, peers Peers) *Runner {
	return &Runner{store: configStore, peers: peers}
}

// PeerReport is what one peer answered, or why it did not.
type PeerReport struct {
	Member string
	URL    string
	// Reached is true only when the answer was stored.
	Reached    bool
	Generation int64
	// Published counts the records that arrived, per kind, omitting an ungranted kind.
	Published map[cluster.Kind]int
	Err       error
	// StatusErr is a status this peer would not report, which is not a failed poll.
	StatusErr error
}

// Poll reads every peer one at a time; an unreachable peer is reported, never cleared.
func (r *Runner) Poll(ctx context.Context) ([]PeerReport, error) {
	if r == nil || r.store == nil || r.peers == nil {
		return nil, nil
	}

	members, err := r.store.ClusterMembers(ctx)
	if err != nil {
		return nil, err
	}

	reports := []PeerReport{}

	for _, member := range members {
		if member.IsSelf || !member.Enabled {
			continue
		}

		reports = append(reports, r.pollMember(ctx, member))
	}

	return reports, nil
}

func (r *Runner) pollMember(ctx context.Context, member store.Member) PeerReport {
	report := PeerReport{Member: member.Name, URL: member.URL}

	token, err := r.store.ClusterMemberToken(ctx, member.ID)
	if err != nil {
		report.Err = err

		return report
	}

	callCtx, cancel := context.WithTimeout(ctx, pollTimeout)
	defer cancel()

	records, err := r.peers.Records(callCtx, member.URL, token)
	if err != nil {
		report.Err = err
		r.markUnreachable(ctx, member, err)

		return report
	}

	report.Generation = records.Generation
	report.Published = map[cluster.Kind]int{}

	for _, kind := range cluster.Kinds() {
		values, published := records.Values(kind)
		if !published {
			continue
		}

		if err := r.store.SaveClusterContribution(ctx, member.ID, kind, records.Generation, values); err != nil {
			report.Err = err

			return report
		}

		report.Published[kind] = len(values)
	}

	if err := r.store.MarkClusterMemberSeen(ctx, member.ID, records.Generation); err != nil {
		report.Err = err

		return report
	}

	report.Reached = true
	report.StatusErr = r.pollStatus(ctx, member)

	return report
}

// markUnreachable records a peer call that failed, on the run's context so a cancelled run marks nobody down.
func (r *Runner) markUnreachable(ctx context.Context, member store.Member, cause error) {
	if err := r.store.MarkClusterMemberUnreachable(ctx, member.ID, peer.TruncateError(cause.Error())); err != nil {
		log.Warn().Err(err).Str("member", member.Name).Msg("Failed to record an unreachable cluster member")
	}
}

// pollStatus reads a peer's own report of itself, after its records and never instead of
// them: a peer too old to have the route still publishes records, so this cannot fail a poll.
func (r *Runner) pollStatus(ctx context.Context, member store.Member) error {
	token, err := r.store.ClusterMemberToken(ctx, member.ID)
	if err != nil {
		return err
	}

	callCtx, cancel := context.WithTimeout(ctx, pollTimeout)
	defer cancel()

	status, err := r.peers.Status(callCtx, member.URL, token)
	if err != nil {
		return err
	}

	return r.store.SaveClusterMemberStatus(ctx, memberStatus(member.ID, *status))
}

// memberStatus copies a peer's report into the row, trusting its counts and nothing else.
func memberStatus(memberID int64, status peer.Status) store.MemberStatus {
	stored := store.MemberStatus{
		MemberID:   memberID,
		Version:    status.Version,
		Generation: status.Generation,
		Peers:      status.Peers,
		Published:  status.Published,
	}

	if status.Run != nil {
		stored.Run = &store.MemberRun{
			At:       status.Run.At,
			Duration: time.Duration(status.Run.DurationMs) * time.Millisecond,
			Source:   status.Run.Source,
			Success:  status.Run.Success,
			Error:    peer.TruncateError(status.Run.Error),
			Replicas: status.Run.Replicas,
			Failed:   status.Run.Failed,
		}
	}

	return stored
}

// Apply writes what the cluster merged to this instance's own primary, before the replicas are synced.
func (r *Runner) Apply(ctx context.Context, primary pihole.Client) error {
	if r == nil || r.store == nil {
		return nil
	}

	if _, err := r.store.ClusterSelf(ctx); err != nil {
		if errors.Is(err, store.ErrSelfRequired) {
			return nil
		}

		return err
	}

	state, err := readPrimary(ctx, primary)
	if err != nil {
		return err
	}

	plans, err := r.planAll(ctx, state)
	if err != nil {
		return err
	}

	if err := writeRecords(ctx, primary, patchOf(plans)); err != nil {
		return err
	}

	// After the patch: a footprint saved before a failed write claims records the Pi-hole never got.
	if err := r.saveFootprints(ctx, plans); err != nil {
		return err
	}

	logApply(plans)
	r.recordEvents(ctx, plans)
	r.recordLocal(ctx, plans)

	return nil
}

// recordLocal files what is on the primary that no member put there, for the console to ask about.
// Like the history, it warns rather than fails: the records are already written.
func (r *Runner) recordLocal(ctx context.Context, plans []plan) {
	for _, kindPlan := range plans {
		if err := r.store.SaveClusterLocalRecords(ctx, kindPlan.kind, localOnly(kindPlan.result)); err != nil {
			log.Warn().Err(err).Str("kind", string(kindPlan.kind)).Msg("Failed to record local records")
		}
	}
}

// localOnly is what the apply left on the Pi-hole without owning: hand-added, not merged.
func localOnly(result cluster.Result) []string {
	owned := make(map[string]bool, len(result.Footprint))
	for _, value := range result.Footprint {
		owned[value] = true
	}

	local := []string{}

	for _, value := range result.Final {
		if !owned[value] {
			local = append(local, value)
		}
	}

	return local
}

// recordEvents files what this apply saw. It runs after the write and warns
// rather than failing: the records are already on the Pi-hole, and losing a
// line of history is not worth abandoning the rest of the sync for.
func (r *Runner) recordEvents(ctx context.Context, plans []plan) {
	events := []store.Event{}

	for _, kindPlan := range plans {
		for _, conflict := range kindPlan.conflicts {
			events = append(events, store.Event{
				Type:    store.EventConflict,
				Kind:    conflict.Kind,
				Name:    conflict.Name,
				Winner:  conflict.Winner,
				Loser:   conflict.Loser,
				Kept:    conflict.Kept,
				Dropped: conflict.Dropped,
			})
		}

		// A drift has no winner and no loser: what it lost to is the cluster, and
		// what changed the record is whoever edited the Pi-hole.
		for _, drift := range kindPlan.result.Drift {
			events = append(events, store.Event{
				Type:    store.EventDrift,
				Kind:    drift.Kind,
				Name:    drift.Name,
				Kept:    drift.Cluster,
				Dropped: drift.Local,
			})
		}
	}

	if err := r.store.RecordClusterEvents(ctx, events); err != nil {
		log.Warn().Err(err).Msg("Failed to record what the cluster apply saw")
	}
}

// planAll decides every mergeable kind, skipping any the policy or the primary will not take.
func (r *Runner) planAll(ctx context.Context, state primaryState) ([]plan, error) {
	plans := make([]plan, 0, len(cluster.Kinds()))

	for _, kind := range cluster.Kinds() {
		if policy := config.ClusterKeyPolicy(kind.ConfigPath()); policy != config.PolicyMerge {
			log.Warn().
				Str("key", kind.ConfigPath()).
				Str("policy", string(policy)).
				Msg("Skipping a cluster record kind that is not merged by policy")

			continue
		}

		// Planned at all, a pinned kind would be merged, written, reported as
		// written and silently dropped by Pi-hole, and its footprint would then
		// claim records that are not there. Skipping leaves the last footprint
		// standing, which is what the Pi-hole still holds.
		if state.pinned[kind.ConfigPath()] {
			log.Warn().
				Str("key", kind.ConfigPath()).
				Msg("Not writing a cluster record kind the primary pins to its environment")

			continue
		}

		kindPlan, err := r.planKind(ctx, kind, state.records[string(kind)])
		if err != nil {
			return nil, err
		}

		plans = append(plans, kindPlan)
	}

	return plans, nil
}

// patchOf collects the kinds whose array actually has to change.
func patchOf(plans []plan) map[string]any {
	patch := map[string]any{}

	for _, kindPlan := range plans {
		if kindPlan.result.Changed {
			patch[string(kindPlan.kind)] = kindPlan.result.Final
		}
	}

	return patch
}

// plan is one kind's decision, kept until the write succeeds.
type plan struct {
	kind      cluster.Kind
	result    cluster.Result
	conflicts []cluster.Conflict
}

func (r *Runner) planKind(ctx context.Context, kind cluster.Kind, onPiHole []string) (plan, error) {
	contributions, err := r.store.ClusterMergeInput(ctx, kind)
	if err != nil {
		return plan{}, err
	}

	footprint, err := r.store.ClusterFootprint(ctx, kind)
	if err != nil {
		return plan{}, err
	}

	decisions, err := r.store.ClusterDecisions(ctx, kind)
	if err != nil {
		return plan{}, err
	}

	merged, conflicts := cluster.Resolve(kind, contributions, decisions)

	return plan{
		kind:      kind,
		result:    cluster.Apply(kind, onPiHole, footprint, merged),
		conflicts: conflicts,
	}, nil
}

// saveFootprints remembers what this instance now owns, every kind of it, written or not.
func (r *Runner) saveFootprints(ctx context.Context, plans []plan) error {
	for _, kindPlan := range plans {
		if err := r.store.SaveClusterFootprint(ctx, kindPlan.kind, kindPlan.result.Footprint); err != nil {
			return err
		}
	}

	return nil
}

// writeRecords patches every changed kind in one request, and writes nothing when nothing changed.
func writeRecords(ctx context.Context, primary pihole.Client, patch map[string]any) error {
	if len(patch) == 0 {
		return nil
	}

	request := model.PatchConfigRequest{Config: model.PatchConfig{DNS: patch}}
	if err := primary.PatchConfig(ctx, &request); err != nil {
		return fmt.Errorf("write cluster records to the primary: %w", err)
	}

	return nil
}

// primaryState is what the primary says about the keys the cluster writes: what is in them, and
// which of them it will refuse to change.
type primaryState struct {
	records map[string][]string
	pinned  map[string]bool
}

// readPrimary reads the record arrays off the primary, the only source for what it did not write,
// and the flags saying which of those keys an FTLCONF_ variable has pinned.
func readPrimary(ctx context.Context, primary pihole.Client) (primaryState, error) {
	state := primaryState{
		records: make(map[string][]string, len(cluster.Kinds())),
		pinned:  make(map[string]bool, len(cluster.Kinds())),
	}

	details, err := primary.GetConfigDetails(ctx)
	if err != nil {
		return state, fmt.Errorf("read primary config: %w", err)
	}

	if _, found := details.Leaf(config.SectionDNS); !found {
		return state, ErrPrimaryConfig
	}

	for _, kind := range cluster.Kinds() {
		value, _ := details.Value(kind.ConfigPath())

		values, err := stringsFrom(value)
		if err != nil {
			return state, fmt.Errorf("read %s from the primary: %w", kind.ConfigPath(), err)
		}

		state.records[string(kind)] = values
		state.pinned[kind.ConfigPath()] = details.EnvPinned(kind.ConfigPath())
	}

	return state, nil
}

// stringsFrom reads one record array out of a configuration response; anything else is an error.
func stringsFrom(value any) ([]string, error) {
	if value == nil {
		return nil, nil
	}

	raw, ok := value.([]any)
	if !ok {
		return nil, fmt.Errorf("%w: expected an array, got %T", ErrPrimaryConfig, value)
	}

	values := make([]string, 0, len(raw))

	for _, item := range raw {
		text, ok := item.(string)
		if !ok {
			return nil, fmt.Errorf("%w: expected a string, got %T", ErrPrimaryConfig, item)
		}

		values = append(values, text)
	}

	return values, nil
}

// logApply is where a conflict and a drift surface until there is a screen for them.
func logApply(plans []plan) {
	for _, kindPlan := range plans {
		// A run that changed nothing is the normal run.
		level := zerolog.DebugLevel
		if kindPlan.result.Changed {
			level = zerolog.InfoLevel
		}

		log.WithLevel(level).
			Str("kind", string(kindPlan.kind)).
			Int("merged", len(kindPlan.result.Footprint)).
			Bool("written", kindPlan.result.Changed).
			Msg("Applied cluster records")

		for _, conflict := range kindPlan.conflicts {
			log.Warn().
				Str("kind", string(conflict.Kind)).
				Str("name", conflict.Name).
				Str("winner", conflict.Winner).
				Str("loser", conflict.Loser).
				Str("kept", conflict.Kept).
				Str("dropped", conflict.Dropped).
				Msg("Two cluster members claim the same name")
		}

		for _, drift := range kindPlan.result.Drift {
			log.Warn().
				Str("kind", string(drift.Kind)).
				Str("name", drift.Name).
				Str("local", drift.Local).
				Str("cluster", drift.Cluster).
				Msg("A cluster record was changed on the Pi-hole and has been reverted")
		}
	}
}

// Records is what is on a primary right now, for the console to offer the ones
// the cluster does not own yet. Nothing in a sync run reads this.
func Records(ctx context.Context, primary pihole.Client) (map[cluster.Kind][]string, error) {
	state, err := readPrimary(ctx, primary)
	if err != nil {
		return nil, err
	}

	records := make(map[cluster.Kind][]string, len(cluster.Kinds()))
	for _, kind := range cluster.Kinds() {
		records[kind] = state.records[string(kind)]
	}

	return records, nil
}
