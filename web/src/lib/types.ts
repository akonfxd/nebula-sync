// These mirror the json the api emits. They are hand written rather than
// generated, so a change in internal/api/dto.go belongs here too.

export type Role = 'admin' | 'viewer';
export type InstanceRole = 'primary' | 'replica';
export type FilterMode = 'none' | 'include' | 'exclude';

export interface Info {
  version: string;
  initialized: boolean;
  authenticated: boolean;
  /** True while the server runs the first-start wizard instead of the console. */
  setup: boolean;
}

export type DatabaseDriver = 'sqlite' | 'postgres';

export interface SetupDatabase {
  driver: DatabaseDriver;
  path: string;
  url: string;
}

export interface SetupDefaults {
  version: string;
  database: SetupDatabase;
  databaseFromEnv: boolean;
  keyFromEnv: boolean;
  generatedKey: string;
  adminFromEnv: boolean;
  passwordMinLength: number;
  bootstrapPath: string;
}

export interface SetupDatabaseReport {
  existing: boolean;
  users: number;
  instances: number;
}

export interface SetupInstance {
  name: string;
  url: string;
  password: string;
}

export interface SetupInput {
  database: SetupDatabase;
  encryptionKey: string;
  storeKey: boolean;
  admin: { username: string; password: string } | null;
  primary: SetupInstance | null;
  replicas: SetupInstance[];
  fullSync: boolean;
  runGravity: boolean;
  cron: string;
}

export interface User {
  id: number;
  username: string;
  role: Role;
  createdAt: string;
  lastLoginAt: string | null;
}

export interface Session {
  user: User;
  expiresAt: string;
}

export interface Instance {
  id: number;
  role: InstanceRole;
  name: string;
  url: string;
  hasPassword: boolean;
  enabled: boolean;
  profileId: number | null;
  position: number;
  updatedAt: string;
}

export interface InstanceInput {
  role: InstanceRole;
  name: string;
  url: string;
  /** Omitted entirely to keep the stored password. */
  password?: string;
  enabled: boolean;
  profileId: number | null;
  position: number;
}

export interface SectionSetting {
  enabled: boolean;
  filter: FilterMode;
  keys: string[];
}

export interface Profile {
  id: number;
  name: string;
  default: boolean;
  inUse: number;
  fullSync: boolean;
  runGravity: boolean;
  gravity: Record<string, boolean>;
  sections: Record<string, SectionSetting>;
}

export type ProfileInput = Omit<Profile, 'id' | 'default' | 'inUse'>;

export interface ReplicaOutcome {
  target: string;
  profile: string;
  mode: string;
  durationMs: number;
  error?: string;
}

export interface Outcome {
  timestamp: string;
  success: boolean;
  mode: string;
  durationMs: number;
  error?: string;
  replicas: ReplicaOutcome[];
}

export interface Run extends Outcome {
  id: number;
  startedAt: string;
  finishedAt: string;
  source: 'startup' | 'schedule' | 'manual';
}

export interface Schedule {
  cron: string;
  nextRun: string | null;
}

export interface Status {
  version: string;
  syncing: boolean;
  schedule: Schedule;
  latest: Outcome | null;
  outcomes: Outcome[];
}

export interface SectionSchema {
  name: string;
  syncable: boolean;
  reason?: string;
}

export interface Schema {
  sections: SectionSchema[];
  gravity: string[];
  filters: FilterMode[];
  userRoles: Role[];
  instanceRoles: InstanceRole[];
  passwordMinLength: number;
}

// The cluster. Everything below is served under /cluster and shown on the
// Advanced tab, which a single site install never has to open.

export type RecordKind = 'hosts' | 'cnameRecords';

export interface ClusterSelf {
  /** False on an instance that has never been named: a single site, not a fault. */
  configured: boolean;
  name: string;
  url: string;
  generation: number;
}

export interface Member {
  id: number;
  name: string;
  url: string;
  /** What this peer may read here. */
  scope: RecordKind[];
  /** What this instance takes from it, which the peer neither sets nor sees. */
  accept: RecordKind[];
  paired: boolean;
  canPoll: boolean;
  canBePolled: boolean;
  isSelf: boolean;
  enabled: boolean;
  /** Computed against the configured threshold at the moment of the request. */
  stale: boolean;
  /** The last poll failed, known at once rather than after the stale window. */
  unreachable: boolean;
  pollError: string;
  pollFailedAt: string | null;
  priority: number;
  generation: number;
  lastSeenAt: string | null;
  updatedAt: string;
}

export interface MemberInput {
  name: string;
  url: string;
  scope?: RecordKind[];
  accept?: RecordKind[];
  enabled?: boolean;
  priority?: number;
}

export interface JoinCode {
  id: number;
  scope: RecordKind[];
  priority: number;
  createdAt: string;
  expiresAt: string;
  usedAt: string | null;
  expired: boolean;
}

/** The code itself is shown once, on the response that minted it. */
export interface MintedJoinCode extends JoinCode {
  code: string;
  /** The code and this site's address as one string; empty while the site has no address. */
  invite: string;
}

/** What a peer answered when asked who it is, with the credential held for it. */
export interface Identity {
  name: string;
  version: string;
  generation: number;
  scope: RecordKind[];
}

export interface PeerResult {
  member: Member;
  grantedScope: RecordKind[];
  peerVersion: string;
}

export interface ClusterSettings {
  staleAfterMinutes: number;
}

export interface ClusterRecords {
  records: Record<RecordKind, string[]>;
}

export interface PrimaryRecord {
  value: string;
  owned: boolean;
}

export interface PrimaryRecords {
  records: Record<RecordKind, PrimaryRecord[]>;
}

export interface ImportReport {
  imported: number;
  skipped: number;
}

export interface Conflict {
  kind: RecordKind;
  name: string;
  winner: string;
  loser: string;
  kept: string;
  dropped: string;
  /** Equal priorities, which an administrator settles; decided once they have. */
  tie: boolean;
  decided: boolean;
}

/** A record on the primary that no cluster member put there. */
export interface LocalRecord {
  kind: RecordKind;
  value: string;
  firstSeenAt: string;
}

/** What is waiting on an administrator: undecided ties and records nobody put there. */
export interface Pending {
  ties: Conflict[];
  local: LocalRecord[];
}

/** One site on the fleet dashboard: this one read now, every other as it last reported. */
export interface FleetSite {
  memberId: number;
  name: string;
  url: string;
  isSelf: boolean;
  enabled: boolean;
  paired: boolean;
  stale: boolean;
  /** This site's last poll of that one failed; never set on this site. */
  unreachable: boolean;
  pollError: string;
  pollFailedAt: string | null;
  /** Empty on a peer that has not answered yet. */
  version: string;
  generation: number;
  /** How many other sites that one polls, which is how a mesh reads as a mesh. */
  peers: number;
  published: Partial<Record<RecordKind, number>>;
  run: FleetRun | null;
  /** Null on this site, read now, and on a peer that has never answered. */
  reportedAt: string | null;
}

/** A site's last sync, the only part of a run that crosses the cluster. */
export interface FleetRun {
  at: string;
  durationMs: number;
  source: string;
  success: boolean;
  error: string;
  replicas: number;
  failed: number;
}

export interface Fleet {
  configured: boolean;
  sites: FleetSite[];
}

export type ClusterEventType = 'conflict' | 'drift';

/** A conflict or a drift an apply saw, counted rather than repeated. */
export interface ClusterEvent {
  id: number;
  type: ClusterEventType;
  kind: RecordKind;
  name: string;
  /** Member names on a conflict, empty on a drift: a drift lost to the cluster. */
  winner: string;
  loser: string;
  kept: string;
  dropped: string;
  occurrences: number;
  firstAt: string;
  lastAt: string;
}
