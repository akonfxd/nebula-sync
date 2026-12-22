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

	return report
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

	onPiHole, err := primaryRecords(ctx, primary)
	if err != nil {
		return err
	}

	plans, err := r.planAll(ctx, onPiHole)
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

	return nil
}

// planAll decides every mergeable kind, skipping any the key policy does not let a cluster merge.
func (r *Runner) planAll(ctx context.Context, onPiHole map[string][]string) ([]plan, error) {
	plans := make([]plan, 0, len(cluster.Kinds()))

	for _, kind := range cluster.Kinds() {
		if policy := config.ClusterKeyPolicy(kind.ConfigPath()); policy != config.PolicyMerge {
			log.Warn().
				Str("key", kind.ConfigPath()).
				Str("policy", string(policy)).
				Msg("Skipping a cluster record kind that is not merged by policy")

			continue
		}

		kindPlan, err := r.planKind(ctx, kind, onPiHole[string(kind)])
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

	merged, conflicts := cluster.Merge(kind, contributions)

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

// primaryRecords reads the record arrays off the primary, the only source for what it did not write.
func primaryRecords(ctx context.Context, primary pihole.Client) (map[string][]string, error) {
	response, err := primary.GetConfig(ctx)
	if err != nil {
		return nil, fmt.Errorf("read primary config: %w", err)
	}

	dns := response.Get(config.SectionDNS)
	if dns == nil {
		return nil, ErrPrimaryConfig
	}

	records := make(map[string][]string, len(cluster.Kinds()))

	for _, kind := range cluster.Kinds() {
		values, err := stringsFrom(dns[string(kind)])
		if err != nil {
			return nil, fmt.Errorf("read %s from the primary: %w", kind.ConfigPath(), err)
		}

		records[string(kind)] = values
	}

	return records, nil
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
