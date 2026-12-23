package sync

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/lovelaze/nebula-sync/internal/config"
	"github.com/lovelaze/nebula-sync/internal/pihole"
	"github.com/lovelaze/nebula-sync/internal/pihole/model"
	"github.com/lovelaze/nebula-sync/internal/sync/filter"
	"github.com/lovelaze/nebula-sync/internal/sync/retry"
)

const cleanupTimeout = 30 * time.Second

// ErrInProgress is returned when a sync is asked for while one is already running.
var ErrInProgress = errors.New("a sync is already running")

// ErrNoPrimary is returned when a sync is asked for before anything is configured.
var ErrNoPrimary = errors.New("no primary is configured")

type Target interface {
	Sync(ctx context.Context, plan Plan) (*Report, error)
}

// ClusterApplier writes the merged cluster records to the primary, as a sync's first step. Nil is fine.
type ClusterApplier interface {
	Apply(ctx context.Context, primary pihole.Client) error
}

type target struct {
	Primary pihole.Client
	Cluster ClusterApplier
}

func NewTarget(primary pihole.Client, clusterApplier ClusterApplier) Target {
	return &target{
		Primary: primary,
		Cluster: clusterApplier,
	}
}

func (target *target) Sync(ctx context.Context, plan Plan) (*Report, error) {
	var err error
	currentRun := newRun(plan)
	log.Info().Str("mode", currentRun.mode).Int("replicas", len(plan.Replicas)).Msg("Running sync")

	defer func() {
		if err != nil {
			log.Error().Err(err).Msg("Error during sync")
		}

		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
		defer cancel()

		target.deleteSessions(cleanupCtx, currentRun)
	}()

	if authErr := target.authenticate(ctx, currentRun); authErr != nil {
		err = fmt.Errorf("authenticate: %w", authErr)
		return currentRun.report(), err
	}

	err = target.syncSteps(ctx, currentRun)
	report := currentRun.report()

	if failed := report.Failed(); failed > 0 {
		log.Warn().Int("failed", failed).Int("succeeded", report.Succeeded()).Msg("Replicas failed during sync")
	}

	if err == nil {
		err = report.Err()
	}

	return report, err
}

func (target *target) syncSteps(ctx context.Context, currentRun *run) error {
	if err := target.applyCluster(ctx); err != nil {
		return fmt.Errorf("apply cluster records: %w", err)
	}

	if err := target.syncTeleporters(ctx, currentRun); err != nil {
		return fmt.Errorf("sync teleporters: %w", err)
	}

	if err := target.syncConfigs(ctx, currentRun); err != nil {
		return fmt.Errorf("sync configs: %w", err)
	}

	if currentRun.runGravity() {
		if err := target.runGravity(ctx, currentRun); err != nil {
			return fmt.Errorf("run gravity: %w", err)
		}
	}

	return nil
}

// applyCluster merges the cluster's records into the primary before anything is copied from it.
func (target *target) applyCluster(ctx context.Context) error {
	if target.Cluster == nil {
		return nil
	}

	return target.Cluster.Apply(ctx, target.Primary)
}

func (target *target) authenticate(ctx context.Context, currentRun *run) error {
	log.Info().Msg("Authenticating clients...")
	if err := target.Primary.PostAuth(ctx); err != nil {
		return fmt.Errorf("primary: %w", err)
	}

	currentRun.forEachReplica("authenticate", func(replica pihole.Client, _ *Settings) error {
		return retry.Fixed(ctx, func() error {
			return replica.PostAuth(ctx)
		}, retry.AttemptsPostAuth)
	})

	return nil
}

func (target *target) deleteSessions(ctx context.Context, currentRun *run) {
	log.Info().Msg("Invalidating sessions...")
	if err := target.Primary.DeleteSession(ctx); err != nil {
		log.Warn().Msgf("Failed to invalidate session for target: %s", target.Primary.String())
	}

	for _, replica := range currentRun.replicas {
		if err := retry.Fixed(ctx, func() error {
			return replica.client.DeleteSession(ctx)
		}, retry.AttemptsDeleteSession); err != nil {
			log.Warn().Msgf("Failed to invalidate session for target: %s", replica.client.String())
		}
	}
}

func (target *target) syncTeleporters(ctx context.Context, currentRun *run) error {
	log.Info().Msg("Syncing teleporters...")
	conf, err := target.Primary.GetTeleporter(ctx)
	if err != nil {
		return fmt.Errorf("primary: %w", err)
	}

	currentRun.forEachReplica("teleporter", func(replica pihole.Client, settings *Settings) error {
		var teleporterRequest *model.PostTeleporterRequest
		if settings.Gravity != nil {
			teleporterRequest = createPostTeleporterRequest(settings.Gravity)
		}

		return retry.Fixed(ctx, func() error {
			return replica.PostTeleporter(ctx, conf, teleporterRequest)
		}, retry.AttemptsPostTeleporter)
	})

	return nil
}

func (target *target) syncConfigs(ctx context.Context, currentRun *run) error {
	log.Info().Msg("Syncing configs...")
	configResponse, err := target.Primary.GetConfig(ctx)
	if err != nil {
		return fmt.Errorf("primary: %w", err)
	}

	currentRun.forEachReplica("config", func(replica pihole.Client, settings *Settings) error {
		configRequest := withoutReplicaPins(ctx, replica, createPatchConfigRequest(settings.Config, configResponse))

		return retry.Fixed(ctx, func() error {
			return replica.PatchConfig(ctx, configRequest)
		}, retry.AttemptsPatchConfig)
	})

	return nil
}

// withoutReplicaPins drops the keys a replica pins to its environment, because FTL refuses the whole
// patch over one of them; a replica that cannot say which keys it pins gets the request unchanged.
func withoutReplicaPins(
	ctx context.Context,
	replica pihole.Client,
	request *model.PatchConfigRequest,
) *model.PatchConfigRequest {
	details, err := replica.GetConfigDetails(ctx)
	if err != nil {
		log.Warn().Err(err).Str("target", replica.String()).
			Msg("Could not read which keys the replica pins to its environment, writing them all")

		return request
	}

	kept, pinned := request.WithoutPinned(details)
	if len(pinned) > 0 {
		log.Warn().Strs("keys", pinned).Str("target", replica.String()).
			Msg("Not writing keys the replica pins to its environment")
	}

	return kept
}

func (target *target) runGravity(ctx context.Context, currentRun *run) error {
	log.Info().Msg("Running gravity...")

	if err := target.Primary.PostRunGravity(ctx); err != nil {
		return fmt.Errorf("primary: %w", err)
	}

	currentRun.forEachReplica("gravity", func(replica pihole.Client, settings *Settings) error {
		if !settings.RunGravity {
			return nil
		}

		return retry.Fixed(ctx, func() error {
			return replica.PostRunGravity(ctx)
		}, retry.AttemptsPostRunGravity)
	})

	return nil
}

func createPatchConfigRequest(config *config.ConfigSettings, configResponse *model.ConfigResponse) *model.PatchConfigRequest {
	patchConfig := model.PatchConfig{}

	if json := filterPatchConfigRequest(config.DNS, configResponse.Get("dns")); json != nil {
		patchConfig.DNS = json
	}
	if json := filterPatchConfigRequest(config.DHCP, configResponse.Get("dhcp")); json != nil {
		patchConfig.DHCP = json
	}
	if json := filterPatchConfigRequest(config.NTP, configResponse.Get("ntp")); json != nil {
		patchConfig.NTP = json
	}
	if json := filterPatchConfigRequest(config.Resolver, configResponse.Get("resolver")); json != nil {
		patchConfig.Resolver = json
	}
	if json := filterPatchConfigRequest(config.Database, configResponse.Get("database")); json != nil {
		patchConfig.Database = json
	}
	if json := filterPatchConfigRequest(config.Misc, configResponse.Get("misc")); json != nil {
		patchConfig.Misc = json
	}
	if json := filterPatchConfigRequest(config.Debug, configResponse.Get("debug")); json != nil {
		patchConfig.Debug = json
	}

	return &model.PatchConfigRequest{Config: patchConfig}
}

func filterPatchConfigRequest(setting *config.ConfigSetting, json map[string]any) map[string]any {
	if setting == nil || !setting.Enabled {
		return nil
	}

	if setting.Filter != nil {
		filteredJSON, err := filter.ByType(setting.Filter.Type, setting.Filter.Keys, json)
		if err != nil {
			log.Warn().Err(err).Msg("Unable to filter json object")
			return nil
		}
		return filteredJSON
	}

	return json
}

func createPostTeleporterRequest(gravity *config.GravitySettings) *model.PostTeleporterRequest {
	return &model.PostTeleporterRequest{
		Config:     false,
		DHCPLeases: gravity.DHCPLeases,
		Gravity: model.PostGravityRequest{
			Group:             gravity.Group,
			Adlist:            gravity.Adlist,
			AdlistByGroup:     gravity.AdlistByGroup,
			Domainlist:        gravity.Domainlist,
			DomainlistByGroup: gravity.DomainlistByGroup,
			Client:            gravity.Client,
			ClientByGroup:     gravity.ClientByGroup,
		},
	}
}
