import type {
  ClusterEvent,
  ClusterRecords,
  ClusterSelf,
  ClusterSettings,
  Conflict,
  Pending,
  Fleet,
  Identity,
  ImportReport,
  Info,
  Instance,
  InstanceInput,
  JoinCode,
  Member,
  MemberInput,
  MintedJoinCode,
  PeerResult,
  PrimaryRecords,
  Profile,
  ProfileInput,
  RecordKind,
  Role,
  Run,
  Schedule,
  Schema,
  Session,
  SetupDatabase,
  SetupDatabaseReport,
  SetupDefaults,
  SetupInput,
  Status,
  User,
} from './types';

/** ApiError carries the status so a caller can tell "not signed in" from "wrong input". */
export class ApiError extends Error {
  readonly status: number;

  constructor(status: number, message: string) {
    super(message);
    this.name = 'ApiError';
    this.status = status;
  }

  get unauthenticated(): boolean {
    return this.status === 401;
  }
}

const base = '/api/v1';

async function request<T>(
  method: string,
  path: string,
  body?: unknown,
  extraHeaders?: Record<string, string>,
): Promise<T> {
  let response: Response;

  const headers: Record<string, string> = { ...extraHeaders };
  if (body !== undefined) {
    headers['Content-Type'] = 'application/json';
  }

  try {
    response = await fetch(base + path, {
      method,
      credentials: 'same-origin',
      headers,
      body: body === undefined ? undefined : JSON.stringify(body),
    });
  } catch {
    throw new ApiError(0, 'the server is unreachable');
  }

  // Read the body even when it is empty: leaving the stream of a 204 unread
  // makes the browser cancel the request after it already succeeded.
  const text = await response.text();
  const payload: unknown = text === '' ? null : JSON.parse(text);

  if (!response.ok) {
    const message =
      payload !== null && typeof payload === 'object' && 'error' in payload
        ? String((payload as { error: unknown }).error)
        : `request failed with status ${response.status}`;

    throw new ApiError(response.status, message);
  }

  return payload as T;
}

const setupHeader = (token: string) => ({ 'X-Setup-Token': token });

/** setup is only served while the first-start wizard runs. */
export const setup = {
  defaults: (token: string) =>
    request<SetupDefaults>('GET', '/setup', undefined, setupHeader(token)),
  testDatabase: (token: string, database: SetupDatabase, encryptionKey: string) =>
    request<SetupDatabaseReport>(
      'POST',
      '/setup/database',
      { database, encryptionKey },
      setupHeader(token),
    ),
  testPiHole: (token: string, url: string, password: string) =>
    request<void>('POST', '/setup/pihole', { url, password }, setupHeader(token)),
  complete: (token: string, input: SetupInput) =>
    request<{ complete: boolean }>('POST', '/setup', input, setupHeader(token)),
};

export const api = {
  info: () => request<Info>('GET', '/info'),
  schema: () => request<Schema>('GET', '/schema'),

  bootstrap: (username: string, password: string) =>
    request<Session>('POST', '/auth/bootstrap', { username, password }),
  login: (username: string, password: string) =>
    request<Session>('POST', '/auth/login', { username, password }),
  logout: () => request<void>('POST', '/auth/logout'),
  session: () => request<Session>('GET', '/auth/session'),
  changeOwnPassword: (currentPassword: string, newPassword: string) =>
    request<Session>('POST', '/auth/password', { currentPassword, newPassword }),

  status: () => request<Status>('GET', '/status'),
  runs: (limit = 25) => request<Run[]>('GET', `/runs?limit=${limit}`),
  sync: () => request<{ status: string }>('POST', '/sync'),
  schedule: () => request<Schedule>('GET', '/schedule'),
  setSchedule: (cron: string) => request<Schedule>('PUT', '/schedule', { cron }),

  instances: () => request<Instance[]>('GET', '/instances'),
  createInstance: (input: InstanceInput) => request<Instance>('POST', '/instances', input),
  updateInstance: (id: number, input: InstanceInput) =>
    request<Instance>('PUT', `/instances/${id}`, input),
  deleteInstance: (id: number) => request<void>('DELETE', `/instances/${id}`),

  profiles: () => request<Profile[]>('GET', '/profiles'),
  createProfile: (input: ProfileInput) => request<Profile>('POST', '/profiles', input),
  updateProfile: (id: number, input: ProfileInput) =>
    request<Profile>('PUT', `/profiles/${id}`, input),
  deleteProfile: (id: number) => request<void>('DELETE', `/profiles/${id}`),

  // The cluster. Everything here is reached from the Advanced tab.
  clusterSelf: () => request<ClusterSelf>('GET', '/cluster/self'),
  nameSelf: (name: string, url: string) =>
    request<ClusterSelf>('PUT', '/cluster/self', { name, url }),

  members: () => request<Member[]>('GET', '/cluster/members'),
  updateMember: (id: number, input: MemberInput) =>
    request<Member>('PUT', `/cluster/members/${id}`, input),
  deleteMember: (id: number) => request<void>('DELETE', `/cluster/members/${id}`),
  checkMember: (id: number) => request<Identity>('POST', `/cluster/members/${id}/check`),

  joinCodes: () => request<JoinCode[]>('GET', '/cluster/join-codes'),
  createJoinCode: (scope: RecordKind[], priority: number) =>
    request<MintedJoinCode>('POST', '/cluster/join-codes', { scope, priority }),
  deleteJoinCode: (id: number) => request<void>('DELETE', `/cluster/join-codes/${id}`),
  pairWithPeer: (url: string, code: string, scope: RecordKind[], priority: number) =>
    request<PeerResult>('POST', '/cluster/peers', { url, code, scope, priority }),
  pairWithInvite: (invite: string, scope: RecordKind[], priority: number) =>
    request<PeerResult>('POST', '/cluster/peers', { invite, scope, priority }),

  clusterSettings: () => request<ClusterSettings>('GET', '/cluster/settings'),
  setClusterSettings: (staleAfterMinutes: number) =>
    request<ClusterSettings>('PUT', '/cluster/settings', { staleAfterMinutes }),

  clusterRecords: () => request<ClusterRecords>('GET', '/cluster/records'),
  addClusterRecord: (kind: RecordKind, value: string) =>
    request<ClusterRecords>('POST', '/cluster/records', { kind, value }),
  // The value goes in the query: a host record carries spaces and a cname
  // record carries commas, and neither survives a path segment.
  deleteClusterRecord: (kind: RecordKind, value: string) =>
    request<void>(
      'DELETE',
      `/cluster/records?kind=${encodeURIComponent(kind)}&value=${encodeURIComponent(value)}`,
    ),
  primaryRecords: () => request<PrimaryRecords>('GET', '/cluster/primary-records'),
  importRecords: () => request<ImportReport>('POST', '/cluster/records/import'),
  conflicts: () => request<Conflict[]>('GET', '/cluster/conflicts'),
  pending: () => request<Pending>('GET', '/cluster/pending'),
  decideTie: (kind: RecordKind, name: string, member: string) =>
    request<void>('PUT', '/cluster/decisions', { kind, name, member }),
  undoDecision: (kind: RecordKind, name: string) =>
    request<void>(
      'DELETE',
      `/cluster/decisions?kind=${encodeURIComponent(kind)}&name=${encodeURIComponent(name)}`,
    ),
  dismissLocal: (kind: RecordKind, value: string) =>
    request<void>('POST', '/cluster/pending/dismiss', { kind, value }),
  fleet: () => request<Fleet>('GET', '/cluster/status'),
  clusterEvents: () => request<ClusterEvent[]>('GET', '/cluster/events'),
  clearClusterEvents: () => request<void>('DELETE', '/cluster/events'),

  users: () => request<User[]>('GET', '/users'),
  createUser: (username: string, password: string, role: Role) =>
    request<User>('POST', '/users', { username, password, role }),
  updateUser: (id: number, changes: { role?: Role; password?: string }) =>
    request<User>('PUT', `/users/${id}`, changes),
  deleteUser: (id: number) => request<void>('DELETE', `/users/${id}`),
};
