<script lang="ts">
  import Modal from '../components/Modal.svelte';
  import { api } from '../lib/api';
  import { app } from '../lib/app.svelte';
  import { ago, duration } from '../lib/format';
  import type {
    ClusterEvent,
    ClusterSelf,
    Conflict,
    FleetSite,
    JoinCode,
    Member,
    MintedJoinCode,
    Pending,
    PrimaryRecord,
    RecordKind,
  } from '../lib/types';

  const kinds: RecordKind[] = ['hosts', 'cnameRecords'];

  const labels: Record<RecordKind, string> = {
    hosts: 'Local DNS records',
    cnameRecords: 'CNAME records',
  };

  const hints: Record<RecordKind, string> = {
    hosts: '10.0.0.1 nas.hq.lan',
    cnameRecords: 'www.hq.lan,nas.hq.lan',
  };

  interface MemberDraft {
    id: number;
    name: string;
    url: string;
    scope: RecordKind[];
    accept: RecordKind[];
    priority: number;
    enabled: boolean;
  }

  let self = $state<ClusterSelf | null>(null);
  let members = $state<Member[]>([]);
  let codes = $state<JoinCode[]>([]);
  let records = $state<Record<RecordKind, string[]>>({ hosts: [], cnameRecords: [] });
  let conflicts = $state<Conflict[]>([]);
  let pending = $state<Pending>({ ties: [], local: [] });
  const waiting = $derived(pending.ties.length + pending.local.length);
  let fleet = $state<FleetSite[]>([]);
  let events = $state<ClusterEvent[]>([]);
  let staleAfterMinutes = $state(360);

  let loading = $state(true);
  let busy = $state(false);

  let naming = $state({ name: '', url: '' });
  let minted = $state<MintedJoinCode | null>(null);
  let invite = $state({ url: '', code: '' });
  // What this site hands out, for a code it mints and for a peer it pairs with alike.
  let grant = $state<{ scope: RecordKind[]; priority: number }>({ scope: [...kinds], priority: 0 });
  /** An invite carries its own address, so the address field is only needed for a bare code. */
  const pastedInvite = $derived(invite.code.includes('@'));
  let draft = $state<MemberDraft | null>(null);
  let removing = $state<Member | null>(null);
  let adding = $state<{ kind: RecordKind; value: string } | null>(null);

  /** onPrimary is only loaded when asked for: it opens a Pi-hole session. */
  let onPrimary = $state<Record<RecordKind, PrimaryRecord[]> | null>(null);
  let primaryError = $state('');

  const configured = $derived(self?.configured === true);
  const peers = $derived(members.filter((member) => !member.isSelf));
  const unowned = $derived.by(() => {
    const listed = onPrimary;
    if (listed === null) {
      return 0;
    }

    return kinds.reduce(
      (total, kind) => total + listed[kind].filter((record) => !record.owned).length,
      0,
    );
  });

  /** published totals the counts a site reported, across every kind it reported. */
  function published(site: FleetSite): number {
    return kinds.reduce((total, kind) => total + (site.published[kind] ?? 0), 0);
  }

  async function refresh() {
    try {
      self = await api.clusterSelf();

      if (!self.configured) {
        return;
      }

      [members, codes, records, conflicts, fleet, events, pending] = await Promise.all([
        api.members(),
        app.admin ? api.joinCodes() : Promise.resolve([]),
        api.clusterRecords().then((answer) => answer.records),
        api.conflicts(),
        api.fleet().then((answer) => answer.sites),
        api.clusterEvents(),
        api.pending(),
      ]);

      staleAfterMinutes = (await api.clusterSettings()).staleAfterMinutes;
    } catch (error) {
      app.fail(error);
    } finally {
      loading = false;
    }
  }

  void refresh();

  /** act runs one mutation, reporting it and reloading what it changed. */
  async function act(message: string, run: () => Promise<unknown>) {
    busy = true;

    try {
      await run();
      app.notify(message);
      await refresh();
    } catch (error) {
      app.fail(error);
    } finally {
      busy = false;
    }
  }

  async function nameSelf() {
    await act('this instance is now a cluster member', () =>
      api.nameSelf(naming.name.trim(), naming.url.trim()),
    );
  }

  async function mint() {
    busy = true;

    try {
      minted = await api.createJoinCode(grant.scope, grant.priority);
      await refresh();
    } catch (error) {
      app.fail(error);
    } finally {
      busy = false;
    }
  }

  async function pair() {
    await act('paired', async () => {
      const result = pastedInvite
        ? await api.pairWithInvite(invite.code.trim(), grant.scope, grant.priority)
        : await api.pairWithPeer(invite.url.trim(), invite.code.trim(), grant.scope, grant.priority);
      invite = { url: '', code: '' };

      return result;
    });
  }

  async function check(member: Member) {
    busy = true;

    try {
      const identity = await api.checkMember(member.id);
      app.notify(`${identity.name} answered, running ${identity.version}`);
    } catch (error) {
      app.fail(error);
    } finally {
      busy = false;
    }
  }

  function edit(member: Member) {
    draft = {
      id: member.id,
      name: member.name,
      url: member.url,
      scope: [...member.scope],
      accept: [...member.accept],
      priority: member.priority,
      enabled: member.enabled,
    };
  }

  async function saveMember() {
    if (draft === null) {
      return;
    }

    const current = draft;

    await act('member saved', async () => {
      const saved = await api.updateMember(current.id, {
        name: current.name.trim(),
        url: current.url.trim(),
        scope: current.scope,
        accept: current.accept,
        priority: current.priority,
        enabled: current.enabled,
      });

      draft = null;

      return saved;
    });
  }

  function toggle(list: RecordKind[], kind: RecordKind): RecordKind[] {
    return list.includes(kind) ? list.filter((item) => item !== kind) : [...list, kind];
  }

  async function reconcile() {
    busy = true;
    primaryError = '';

    try {
      onPrimary = (await api.primaryRecords()).records;
    } catch (error) {
      onPrimary = null;
      primaryError = error instanceof Error ? error.message : String(error);
    } finally {
      busy = false;
    }
  }

  async function importRecords() {
    busy = true;

    try {
      const report = await api.importRecords();
      app.notify(`${report.imported} adopted, ${report.skipped} already published`);
      await refresh();
      await reconcile();
    } catch (error) {
      app.fail(error);
    } finally {
      busy = false;
    }
  }
</script>

<div class="stack">
  <div>
    <h1>Advanced</h1>
    <p class="muted small">
      A nebula cluster: one nebula-sync per network, each the primary holder for its own
      Pi-holes, sharing local DNS records with the others.
    </p>
  </div>

  {#if loading}
    <p class="empty">Loading…</p>
  {:else if !configured}
    <section class="card stack">
      <div>
        <h2>This instance is not in a cluster</h2>
        <p class="muted small">
          A single site needs nothing here. Naming this instance is what makes it a cluster
          member: peers address it by that name, and the address is the one they will poll.
        </p>
      </div>

      {#if app.admin}
        <form
          class="stack"
          onsubmit={(event) => {
            event.preventDefault();
            void nameSelf();
          }}
        >
          <div class="grid">
            <div>
              <label for="self-name">Name</label>
              <input id="self-name" bind:value={naming.name} placeholder="hq" required />
            </div>
            <div>
              <label for="self-url">Address peers reach this instance at</label>
              <input
                id="self-url"
                class="mono"
                bind:value={naming.url}
                placeholder="http://hq.lan:8080"
                required
              />
            </div>
          </div>

          <div class="row">
            <button type="submit" class="primary" disabled={busy}>Join a cluster</button>
          </div>
        </form>
      {/if}
    </section>
  {:else}
    <section class="card stack">
      <div class="row spread wrap">
        <div>
          <h2>{self?.name}</h2>
          <p class="muted small mono">{self?.url}</p>
        </div>
        <span class="pill">generation {self?.generation}</span>
      </div>
    </section>

    {#if waiting > 0}
      <section class="card flush attention">
        <div class="head row spread">
          <h2>Needs a decision</h2>
          <span class="pill bad">{waiting} waiting</span>
        </div>

        {#if pending.ties.length > 0}
          <div class="head">
            <p class="muted small">
              Two members of equal priority claim the same name. Until somebody chooses, this
              site keeps the record shown first; a choice applies on the next sync, here only.
            </p>
          </div>
          <div class="scroll-x">
            <table>
              <thead>
                <tr>
                  <th>Name</th>
                  <th>Kept for now</th>
                  <th>Also claimed</th>
                  {#if app.admin}<th></th>{/if}
                </tr>
              </thead>
              <tbody>
                {#each pending.ties as tie (tie.kind + tie.name + tie.loser)}
                  <tr>
                    <td class="mono small">{tie.name}</td>
                    <td class="small">
                      <span class="mono">{tie.kept}</span>
                      <span class="muted">from {tie.winner}</span>
                    </td>
                    <td class="small">
                      <span class="mono">{tie.dropped}</span>
                      <span class="muted">from {tie.loser}</span>
                    </td>
                    {#if app.admin}
                      <td class="row">
                        <button
                          class="small"
                          disabled={busy}
                          onclick={() =>
                            act(`${tie.name} stays with ${tie.winner}`, () =>
                              api.decideTie(tie.kind, tie.name, tie.winner),
                            )}
                        >
                          Keep {tie.winner}
                        </button>
                        <button
                          class="small"
                          disabled={busy}
                          onclick={() =>
                            act(`${tie.name} goes to ${tie.loser} on the next sync`, () =>
                              api.decideTie(tie.kind, tie.name, tie.loser),
                            )}
                        >
                          Use {tie.loser}
                        </button>
                      </td>
                    {/if}
                  </tr>
                {/each}
              </tbody>
            </table>
          </div>
        {/if}

        {#if pending.local.length > 0}
          <div class="head">
            <p class="muted small">
              On this site's primary, put there by hand: no cluster member wrote it. Adopting
              publishes it to every peer; ignoring leaves it on the Pi-hole and stops asking.
            </p>
          </div>
          <div class="scroll-x">
            <table>
              <thead>
                <tr>
                  <th>Record</th>
                  <th>Seen since</th>
                  {#if app.admin}<th></th>{/if}
                </tr>
              </thead>
              <tbody>
                {#each pending.local as record (record.kind + record.value)}
                  <tr>
                    <td class="small">
                      <span class="mono">{record.value}</span>
                      <span class="muted">{labels[record.kind]}</span>
                    </td>
                    <td class="small">{ago(record.firstSeenAt)}</td>
                    {#if app.admin}
                      <td class="row">
                        <button
                          class="small"
                          disabled={busy}
                          onclick={() =>
                            act('adopted', () => api.addClusterRecord(record.kind, record.value))}
                        >
                          Adopt
                        </button>
                        <button
                          class="small"
                          disabled={busy}
                          onclick={() =>
                            act('ignored', () => api.dismissLocal(record.kind, record.value))}
                        >
                          Ignore
                        </button>
                      </td>
                    {/if}
                  </tr>
                {/each}
              </tbody>
            </table>
          </div>
        {/if}
      </section>
    {/if}

    <section class="card flush">
      <div class="head">
        <h2>Fleet</h2>
        <p class="muted small">
          This site as it is now, every other as it last reported itself. A site that has gone
          quiet is shown as it last was rather than dropped, so a broken link reads as a stale
          site and not as a shrinking cluster.
        </p>
      </div>

      <div class="scroll-x">

      <table>
        <thead>
          <tr>
            <th>Site</th>
            <th>Version</th>
            <th>Publishes</th>
            <th>Polls</th>
            <th>Last sync</th>
            <th>Heard</th>
          </tr>
        </thead>
        <tbody>
          {#each fleet as site (site.memberId)}
            <tr>
              <td>
                <div class="row wrap">
                  <span>{site.name}</span>
                  {#if site.isSelf}<span class="pill">this one</span>{/if}
                  {#if site.unreachable}
                    <span class="pill bad" title={site.pollError}>unreachable</span>
                  {:else if site.stale}
                    <span class="pill bad">stale</span>
                  {/if}
                  {#if !site.enabled}<span class="pill">disabled</span>{/if}
                  {#if !site.paired}<span class="pill bad">half paired</span>{/if}
                </div>
                <span class="muted small mono">{site.url}</span>
              </td>
              <td class="small mono">{site.version || '—'}</td>
              <td class="small">{site.isSelf || site.reportedAt !== null ? published(site) : '—'}</td>
              <td class="small">{site.isSelf || site.version ? site.peers : '—'}</td>
              <td class="small">
                {#if site.run === null}
                  <span class="muted">never</span>
                {:else}
                  <span class="pill {site.run.success ? 'ok' : 'bad'}">
                    {site.run.success ? 'ok' : 'failed'}
                  </span>
                  <span class="muted">
                    {ago(site.run.at)} · {duration(site.run.durationMs)}
                    {#if site.run.replicas > 0}
                      · {site.run.replicas - site.run.failed}/{site.run.replicas} replicas
                    {/if}
                  </span>
                  {#if site.run.error !== ''}
                    <div class="muted small mono">{site.run.error}</div>
                  {/if}
                {/if}
              </td>
              <td class="small muted">
                {#if site.isSelf}
                  read now
                {:else if site.reportedAt === null}
                  not yet
                {:else}
                  {ago(site.reportedAt)}
                {/if}
                {#if site.unreachable && site.pollFailedAt !== null}
                  <div class="bad-text">no answer {ago(site.pollFailedAt)}</div>
                  <div class="mono">{site.pollError}</div>
                {/if}
              </td>
            </tr>
          {/each}
        </tbody>
      </table>
      </div>
    </section>

    <section class="card flush">
      <div class="head row spread">
        <h2>Members</h2>
        <span class="muted small">{peers.length} peer{peers.length === 1 ? '' : 's'}</span>
      </div>

      {#if peers.length === 0}
        <p class="empty">No peers yet. Pair with one below.</p>
      {:else}
        <div class="scroll-x">
        <table>
          <thead>
            <tr>
              <th>Name</th>
              <th>Address</th>
              <th>Priority</th>
              <th>Reads</th>
              <th>Accepted</th>
              <th>State</th>
              <th>Last answer</th>
              {#if app.admin}<th></th>{/if}
            </tr>
          </thead>
          <tbody>
            {#each peers as member (member.id)}
              <tr>
                <td>{member.name}</td>
                <td class="mono small">{member.url}</td>
                <td>{member.priority}</td>
                <td class="small">{member.scope.join(', ') || '—'}</td>
                <td class="small">{member.accept.join(', ') || '—'}</td>
                <td>
                  {#if !member.enabled}
                    <span class="pill">disabled</span>
                  {:else if !member.paired}
                    <span class="pill bad">half paired</span>
                  {:else if member.unreachable}
                    <span class="pill bad" title={member.pollError}>unreachable</span>
                  {:else if member.stale}
                    <span class="pill bad">stale</span>
                  {:else}
                    <span class="pill ok">paired</span>
                  {/if}
                </td>
                <td class="small">{ago(member.lastSeenAt)}</td>
                {#if app.admin}
                  <td class="row">
                    <button class="small" onclick={() => edit(member)}>Edit</button>
                    <button class="small" disabled={busy || !member.canPoll} onclick={() => check(member)}>
                      Check
                    </button>
                    <button class="small danger" onclick={() => (removing = member)}>Revoke</button>
                  </td>
                {/if}
              </tr>
            {/each}
          </tbody>
        </table>
        </div>
      {/if}
    </section>

    {#if app.admin}
      <section class="card stack">
        <div>
          <h2>Pairing</h2>
          <p class="muted small">
            Pairing hands out a credential in each direction at once. Mint a code here and
            paste it at the other site, or paste one of theirs below.
          </p>
        </div>

        <div class="grant">
          <div class="stack tight">
            <strong class="small">This site grants the other</strong>
            {#each kinds as kind (kind)}
              <label class="check">
                <input
                  type="checkbox"
                  checked={grant.scope.includes(kind)}
                  onchange={() => (grant.scope = toggle(grant.scope, kind))}
                />
                <span>{labels[kind]}</span>
              </label>
            {/each}
          </div>
          <div>
            <label for="grant-priority">At priority</label>
            <input id="grant-priority" type="number" bind:value={grant.priority} />
            <p class="muted small">Used by the code you mint and by the peer you pair with below.</p>
          </div>
        </div>

        <div class="row">
          <button disabled={busy} onclick={mint}>Mint a join code</button>
        </div>

        {#if minted !== null}
          <div class="code">
            {#if minted.invite !== ''}
              <p class="mono">{minted.invite}</p>
              <p class="muted small">
                Paste this whole invite at the other site. Shown once: only the code's digest
                was stored, so losing it means minting another.
              </p>
            {:else}
              <p class="mono">{minted.code}</p>
              <p class="muted small">
                This site has no address yet, so this is a bare code: the other site also needs
                this site's address. Shown once.
              </p>
            {/if}
          </div>
        {/if}

        {#if codes.length > 0}
          <div class="scroll-x">
          <table>
            <thead>
              <tr>
                <th>Minted</th>
                <th>Grants</th>
                <th>Expires</th>
                <th>State</th>
                <th></th>
              </tr>
            </thead>
            <tbody>
              {#each codes as code (code.id)}
                <tr>
                  <td class="small">{ago(code.createdAt)}</td>
                  <td class="small">
                    {code.scope.join(', ') || '—'} · priority {code.priority}
                  </td>
                  <td class="small">{ago(code.expiresAt)}</td>
                  <td>
                    {#if code.usedAt !== null}
                      <span class="pill ok">used</span>
                    {:else if code.expired}
                      <span class="pill">expired</span>
                    {:else}
                      <span class="pill">open</span>
                    {/if}
                  </td>
                  <td>
                    <button
                      class="small danger"
                      disabled={busy}
                      onclick={() => act('join code revoked', () => api.deleteJoinCode(code.id))}
                    >
                      Revoke
                    </button>
                  </td>
                </tr>
              {/each}
            </tbody>
          </table>
          </div>
        {/if}

        <form
          class="stack"
          onsubmit={(event) => {
            event.preventDefault();
            void pair();
          }}
        >
          <div class="grid">
            <div>
              <label for="peer-code">Their invite</label>
              <input
                id="peer-code"
                class="mono"
                bind:value={invite.code}
                placeholder="code@http://branch.lan:8080"
                required
              />
              <p class="muted small">Or a bare join code, with their address beside it.</p>
            </div>
            <div>
              <label for="peer-url">Peer address</label>
              <input
                id="peer-url"
                class="mono"
                bind:value={invite.url}
                placeholder={pastedInvite ? 'carried by the invite' : 'http://branch.lan:8080'}
                disabled={pastedInvite}
                required={!pastedInvite}
              />
            </div>
          </div>

          <div class="row">
            <button type="submit" class="primary" disabled={busy}>Pair</button>
          </div>
        </form>
      </section>
    {/if}

    <section class="card stack">
      <div>
        <h2>Records this instance publishes</h2>
        <p class="muted small">
          These are shared with every peer that is granted the kind. They are kept here, not
          read back from the Pi-hole: after a merge the Pi-hole holds every other site's
          records too.
        </p>
      </div>

      {#each kinds as kind (kind)}
        <div class="stack tight">
          <div class="row spread">
            <strong class="small">{labels[kind]}</strong>
            {#if app.admin}
              <button class="small" onclick={() => (adding = { kind, value: '' })}>Add</button>
            {/if}
          </div>

          {#if records[kind].length === 0}
            <p class="muted small">None.</p>
          {:else}
            <ul class="records">
              {#each records[kind] as value (value)}
                <li class="row spread">
                  <span class="mono small">{value}</span>
                  {#if app.admin}
                    <button
                      class="small danger"
                      disabled={busy}
                      onclick={() =>
                        act('record removed', () => api.deleteClusterRecord(kind, value))}
                    >
                      Remove
                    </button>
                  {/if}
                </li>
              {/each}
            </ul>
          {/if}
        </div>
      {/each}
    </section>

    <!-- Reading the primary is an admin route, so a viewer is not offered a button that can only fail. -->
    {#if app.admin}
    <section class="card stack">
      <div class="row spread wrap">
        <div>
          <h2>Reconcile with the primary</h2>
          <p class="muted small">
            What is on this site's own Pi-hole right now. Adopting a record publishes it to
            every peer, which is why it is a button and not a step of a sync.
          </p>
        </div>
        <button disabled={busy} onclick={reconcile}>Read the primary</button>
      </div>

      {#if primaryError !== ''}
        <p class="muted small">{primaryError}</p>
      {:else if onPrimary !== null}
        {#each kinds as kind (kind)}
          <div class="stack tight">
            <strong class="small">{labels[kind]}</strong>
            {#if onPrimary[kind].length === 0}
              <p class="muted small">None.</p>
            {:else}
              <ul class="records">
                {#each onPrimary[kind] as record (record.value)}
                  <li class="row spread">
                    <span class="mono small">{record.value}</span>
                    {#if record.owned}
                      <span class="pill ok">published</span>
                    {:else}
                      <span class="pill">local only</span>
                    {/if}
                  </li>
                {/each}
              </ul>
            {/if}
          </div>
        {/each}

        {#if unowned > 0}
          <div class="row">
            <button class="primary" disabled={busy} onclick={importRecords}>
              Adopt {unowned} local record{unowned === 1 ? '' : 's'}
            </button>
          </div>
        {/if}
      {/if}
    </section>
    {/if}

    <section class="card flush">
      <div class="head">
        <h2>Conflicts</h2>
        <p class="muted small">
          Two members claiming one name. The higher priority keeps it; nothing is stored, so
          changing a priority decides it the other way at once. Equal priorities wait for a
          choice under Needs a decision.
        </p>
      </div>

      {#if conflicts.length === 0}
        <p class="empty">None.</p>
      {:else}
        <div class="scroll-x">
        <table>
          <thead>
            <tr>
              <th>Name</th>
              <th>Kept</th>
              <th>Dropped</th>
              {#if app.admin}<th></th>{/if}
            </tr>
          </thead>
          <tbody>
            {#each conflicts as conflict (conflict.kind + conflict.name + conflict.loser)}
              <tr>
                <td class="small">
                  <span class="mono">{conflict.name}</span>
                  {#if conflict.decided}
                    <span class="pill ok">chosen</span>
                  {:else if conflict.tie}
                    <span class="pill bad">tie</span>
                  {/if}
                </td>
                <td class="small">
                  <span class="mono">{conflict.kept}</span>
                  <span class="muted">from {conflict.winner}</span>
                </td>
                <td class="small">
                  <span class="mono">{conflict.dropped}</span>
                  <span class="muted">from {conflict.loser}</span>
                </td>
                {#if app.admin}
                  <td>
                    {#if conflict.decided}
                      <button
                        class="small"
                        disabled={busy}
                        onclick={() =>
                          act(`${conflict.name} is a tie again`, () =>
                            api.undoDecision(conflict.kind, conflict.name),
                          )}
                      >
                        Undo choice
                      </button>
                    {/if}
                  </td>
                {/if}
              </tr>
            {/each}
          </tbody>
        </table>
        </div>
      {/if}
    </section>

    <section class="card flush">
      <div class="head row spread">
        <div>
          <h2>What the applies have seen</h2>
          <p class="muted small">
            Every conflict decided and every local edit reverted, each counted rather than
            repeated. A drift is only here: unlike a conflict it cannot be worked out again
            later, because it was a fact about the Pi-hole at the moment of a run.
          </p>
        </div>
        {#if app.admin && events.length > 0}
          <button
            disabled={busy}
            onclick={() => void act('history cleared', () => api.clearClusterEvents())}
          >
            Clear
          </button>
        {/if}
      </div>

      {#if events.length === 0}
        <p class="empty">Nothing. Every apply so far agreed with the cluster.</p>
      {:else}
        <div class="scroll-x">
        <table>
          <thead>
            <tr>
              <th>What</th>
              <th>Name</th>
              <th>Kept</th>
              <th>Dropped</th>
              <th>Seen</th>
            </tr>
          </thead>
          <tbody>
            {#each events as event (event.id)}
              <tr>
                <td class="small">
                  <span class="pill {event.type === 'drift' ? 'bad' : ''}">{event.type}</span>
                </td>
                <td class="mono small">{event.name}</td>
                <td class="small">
                  <span class="mono">{event.kept}</span>
                  {#if event.winner !== ''}<span class="muted">from {event.winner}</span>{/if}
                </td>
                <td class="small">
                  <span class="mono">{event.dropped}</span>
                  {#if event.loser !== ''}
                    <span class="muted">from {event.loser}</span>
                  {:else}
                    <span class="muted">edited on the Pi-hole</span>
                  {/if}
                </td>
                <td class="small muted">
                  {event.occurrences}× · {ago(event.lastAt)}
                </td>
              </tr>
            {/each}
          </tbody>
        </table>
        </div>
      {/if}
    </section>

    {#if app.admin}
      <section class="card stack">
        <div>
          <h2>Cluster settings</h2>
          <p class="muted small">
            How long a peer may go without answering before it is called stale. Its last known
            records are kept either way: dropping them would break resolution everywhere for
            the names that site owns.
          </p>
        </div>

        <form
          class="row"
          onsubmit={(event) => {
            event.preventDefault();
            void act('threshold saved', () => api.setClusterSettings(staleAfterMinutes));
          }}
        >
          <div>
            <label for="stale">Stale after (minutes)</label>
            <input id="stale" type="number" min="1" bind:value={staleAfterMinutes} />
          </div>
          <button type="submit" disabled={busy}>Save</button>
        </form>
      </section>
    {/if}
  {/if}
</div>

{#if draft !== null}
  <Modal title="Edit {draft.name}" {busy} onclose={() => (draft = null)} onconfirm={saveMember}>
    <div class="grid">
      <div>
        <label for="member-name">Name</label>
        <input id="member-name" bind:value={draft.name} required />
      </div>
      <div>
        <label for="member-url">Address</label>
        <input id="member-url" class="mono" bind:value={draft.url} required />
      </div>
    </div>

    <div>
      <label for="member-priority">Priority</label>
      <input id="member-priority" type="number" bind:value={draft.priority} />
      <p class="muted small">Highest priority keeps a contested name.</p>
    </div>

    <div class="stack tight">
      <strong class="small">This peer may read</strong>
      {#each kinds as kind (kind)}
        <label class="check">
          <input
            type="checkbox"
            checked={draft.scope.includes(kind)}
            onchange={() => draft && (draft.scope = toggle(draft.scope, kind))}
          />
          <span>{labels[kind]}</span>
        </label>
      {/each}
    </div>

    <div class="stack tight">
      <strong class="small">Accept from this peer</strong>
      <p class="muted small">
        The other half of the profile, and the one the peer has no say in. Narrowing it
        retracts what was already applied on the next run.
      </p>
      {#each kinds as kind (kind)}
        <label class="check">
          <input
            type="checkbox"
            checked={draft.accept.includes(kind)}
            onchange={() => draft && (draft.accept = toggle(draft.accept, kind))}
          />
          <span>{labels[kind]}</span>
        </label>
      {/each}
    </div>

    <label class="check">
      <input type="checkbox" bind:checked={draft.enabled} />
      <span>Poll this peer, and answer it</span>
    </label>
  </Modal>
{/if}

{#if removing !== null}
  <Modal
    title="Revoke {removing.name}"
    {busy}
    danger
    confirmLabel="Revoke"
    onclose={() => (removing = null)}
    onconfirm={() =>
      removing &&
      act('member revoked', async () => {
        await api.deleteMember(removing!.id);
        removing = null;
      })}
  >
    <p>
      Remove <strong>{removing.name}</strong>? Both credentials go with it, and its records
      leave this site's Pi-hole on the next run. No other peer is re-keyed.
    </p>
  </Modal>
{/if}

{#if adding !== null}
  <Modal
    title="Add a record"
    {busy}
    confirmLabel="Add"
    onclose={() => (adding = null)}
    onconfirm={() =>
      adding &&
      act('record added', async () => {
        await api.addClusterRecord(adding!.kind, adding!.value.trim());
        adding = null;
      })}
  >
    <div>
      <label for="record-value">{labels[adding.kind]}</label>
      <input
        id="record-value"
        class="mono"
        bind:value={adding.value}
        placeholder={hints[adding.kind]}
        required
      />
      <p class="muted small">
        Published to every peer granted this kind. Pi-hole stores it verbatim.
      </p>
    </div>
  </Modal>
{/if}

<style>
  .bad-text {
    color: var(--bad);
  }

  .head {
    padding: 1rem 1rem 0;
  }

  .stack.tight {
    gap: 0.4rem;
  }

  .records {
    display: flex;
    flex-direction: column;
    gap: 0.3rem;
    padding: 0;
    margin: 0;
    list-style: none;
  }

  .records li {
    padding: 0.35rem 0.5rem;
    border-radius: 6px;
    background: var(--surface-2, rgb(127 127 127 / 8%));
  }

  .attention {
    border-color: var(--bad);
  }

  .grant {
    display: flex;
    flex-wrap: wrap;
    gap: 1rem 2rem;
    align-items: flex-start;
  }

  .code {
    padding: 0.75rem;
    border: 1px dashed var(--border);
    border-radius: 6px;
  }

  .code p {
    margin: 0;
    overflow-wrap: anywhere;
  }
</style>
