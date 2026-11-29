<script lang="ts">
  import { api, setup } from '../lib/api';
  import { app } from '../lib/app.svelte';
  import type {
    DatabaseDriver,
    SetupDatabaseReport,
    SetupDefaults,
    SetupInput,
    SetupInstance,
  } from '../lib/types';

  type Step = 'token' | 'database' | 'key' | 'admin' | 'pihole' | 'sync' | 'review' | 'done';

  const steps: { id: Step; label: string }[] = [
    { id: 'database', label: 'Database' },
    { id: 'key', label: 'Encryption' },
    { id: 'admin', label: 'Administrator' },
    { id: 'pihole', label: 'Pi-holes' },
    { id: 'sync', label: 'Sync' },
    { id: 'review', label: 'Review' },
  ];

  let step = $state<Step>('token');
  let busy = $state(false);
  let problem = $state('');

  let token = $state('');
  let defaults = $state<SetupDefaults | null>(null);

  // Database
  let driver = $state<DatabaseDriver>('sqlite');
  let sqlitePath = $state('');
  let pgMode = $state<'fields' | 'url'>('fields');
  let pg = $state({
    host: 'postgres',
    port: '5432',
    database: 'nebula_sync',
    user: 'nebula_sync',
    password: '',
    sslmode: 'disable',
  });
  let pgUrl = $state('');
  let report = $state<SetupDatabaseReport | null>(null);
  let testedFor = $state('');

  // Encryption
  let keyChoice = $state<'generated' | 'own'>('generated');
  let ownKey = $state('');
  let storeKey = $state(true);
  let keyCopied = $state(false);

  // Administrator
  let adminUser = $state('admin');
  let adminPassword = $state('');
  let adminConfirm = $state('');

  // Pi-holes
  let primary = $state<SetupInstance>({ name: '', url: '', password: '' });
  let replicas = $state<SetupInstance[]>([]);
  let checks = $state<Record<string, 'ok' | string>>({});

  // Sync
  let fullSync = $state(true);
  let runGravity = $state(true);
  let cron = $state('0 * * * *');

  const order = $derived(steps.map((s) => s.id));
  const position = $derived(order.indexOf(step));

  const databaseUrl = $derived(
    pgMode === 'url'
      ? pgUrl.trim()
      : `postgres://${encodeURIComponent(pg.user)}:${encodeURIComponent(pg.password)}@${pg.host}:${pg.port}/${encodeURIComponent(pg.database)}?sslmode=${pg.sslmode}`,
  );

  const database = $derived({
    driver,
    path: driver === 'sqlite' ? sqlitePath.trim() : '',
    url: driver === 'postgres' ? databaseUrl : '',
  });

  const databaseKey = $derived(JSON.stringify(database));
  const encryptionKey = $derived(
    defaults?.keyFromEnv ? '' : keyChoice === 'generated' ? (defaults?.generatedKey ?? '') : ownKey.trim(),
  );

  const existing = $derived(report?.existing === true && testedFor === databaseKey);
  const needsAdmin = $derived(!defaults?.adminFromEnv && !(existing && (report?.users ?? 0) > 0));
  const minLength = $derived(defaults?.passwordMinLength ?? 10);

  function say(error: unknown) {
    problem = error instanceof Error ? error.message : String(error);
  }

  async function unlock(event: SubmitEvent) {
    event.preventDefault();
    busy = true;
    problem = '';

    try {
      defaults = await setup.defaults(token.trim());
      token = token.trim();
      driver = defaults.database.driver;
      sqlitePath = defaults.database.path;
      step = 'database';
    } catch (error) {
      say(error);
    } finally {
      busy = false;
    }
  }

  async function testDatabase(): Promise<boolean> {
    busy = true;
    problem = '';

    try {
      report = await setup.testDatabase(token, database, encryptionKey);
      testedFor = databaseKey;

      return true;
    } catch (error) {
      report = null;
      testedFor = '';
      say(error);

      return false;
    } finally {
      busy = false;
    }
  }

  async function testPiHole(key: string, instance: SetupInstance) {
    busy = true;
    problem = '';

    try {
      await setup.testPiHole(token, instance.url, instance.password);
      checks = { ...checks, [key]: 'ok' };
    } catch (error) {
      checks = { ...checks, [key]: error instanceof Error ? error.message : String(error) };
    } finally {
      busy = false;
    }
  }

  function go(next: Step) {
    problem = '';
    step = next;
  }

  async function forward(event: SubmitEvent) {
    event.preventDefault();
    problem = '';

    switch (step) {
      case 'database':
        // The key step may change what an existing database reports, so the
        // test is repeated there; this one only proves the database is reachable.
        if (testedFor !== databaseKey && !(await testDatabase())) {
          return;
        }

        go('key');
        break;
      case 'key':
        if (!defaults?.keyFromEnv && encryptionKey === '') {
          problem = 'an encryption key is required';
          return;
        }

        if (existing && !(await testDatabase())) {
          return;
        }

        go(needsAdmin ? 'admin' : existing ? 'review' : 'pihole');
        break;
      case 'admin':
        if (adminPassword.length < minLength) {
          problem = `the password must be at least ${minLength} characters`;
          return;
        }

        if (adminPassword !== adminConfirm) {
          problem = 'the passwords do not match';
          return;
        }

        go(existing ? 'review' : 'pihole');
        break;
      case 'pihole':
        if (primary.url.trim() === '' && replicas.length > 0) {
          problem = 'replicas need a primary to sync from';
          return;
        }

        go('sync');
        break;
      case 'sync':
        go('review');
        break;
      case 'review':
        await finish();
        break;
    }
  }

  function back() {
    problem = '';

    if (step === 'review' && existing) {
      go(needsAdmin ? 'admin' : 'key');
    } else if (step === 'pihole' && !needsAdmin) {
      go('key');
    } else if (position > 0) {
      go(order[position - 1]);
    }
  }

  async function copyKey() {
    try {
      await navigator.clipboard.writeText(encryptionKey);
      keyCopied = true;
    } catch {
      keyCopied = false;
    }
  }

  function input(): SetupInput {
    const filled = (instance: SetupInstance) => instance.url.trim() !== '';

    return {
      database,
      encryptionKey,
      storeKey,
      admin: needsAdmin ? { username: adminUser.trim(), password: adminPassword } : null,
      primary: filled(primary) ? $state.snapshot(primary) : null,
      replicas: replicas.filter(filled).map((replica) => $state.snapshot(replica)),
      fullSync,
      runGravity,
      cron: cron.trim(),
    };
  }

  async function finish() {
    busy = true;

    try {
      await setup.complete(token, input());
      step = 'done';
      void waitForConsole();
    } catch (error) {
      say(error);
    } finally {
      busy = false;
    }
  }

  /** waitForConsole polls until the real server has taken over the port. */
  async function waitForConsole() {
    for (let attempt = 0; attempt < 60; attempt++) {
      await new Promise((resolve) => setTimeout(resolve, 1000));

      try {
        const info = await api.info();
        if (!info.setup) {
          await app.load();
          return;
        }
      } catch {
        // the server is between the wizard and the console
      }
    }

    problem = 'the console did not come up, check the service log';
  }
</script>

<main>
  <div class="card stack wizard">
    <div>
      <h1>Set up nebula-sync</h1>
      <p class="muted small">
        Nothing is configured yet. This runs once; everything here can be changed later in the console
        except where the database lives.
      </p>
    </div>

    {#if step !== 'token' && step !== 'done'}
      <ol class="steps" aria-label="Setup progress">
        {#each steps as item, index (item.id)}
          <li class:current={item.id === step} class:past={index < position}>{item.label}</li>
        {/each}
      </ol>
    {/if}

    {#if problem}
      <p class="error" role="alert">{problem}</p>
    {/if}

    {#if step === 'token'}
      <form class="stack" onsubmit={unlock}>
        <div>
          <label for="setup-token">Setup token</label>
          <input id="setup-token" class="mono" bind:value={token} required autocomplete="off" />
          <p class="muted small">
            It is printed in the service log, for example by
            <span class="mono">docker logs nebula-sync</span>. It stops anyone else on the network from
            claiming this install first.
          </p>
        </div>
        <button type="submit" class="primary" disabled={busy}>{busy ? 'Checking…' : 'Continue'}</button>
      </form>
    {:else if step === 'done'}
      <div class="stack">
        <p><span class="pill ok">done</span> Setup is complete.</p>
        <p class="muted">Starting the console{needsAdmin ? ', then sign in with the account you just created' : ''}…</p>
        {#if !storeKey && !defaults?.keyFromEnv}
          <p class="error">
            The encryption key was not saved. Set <span class="mono">ENCRYPTION_KEY</span> to it before
            the next restart, or the stored Pi-hole passwords cannot be read.
          </p>
        {/if}
      </div>
    {:else}
      <form class="stack" onsubmit={forward}>
        {#if step === 'database'}
          {#if defaults?.databaseFromEnv}
            <p class="muted">
              The database is set by the environment (<span class="mono">DB_DRIVER</span> /
              <span class="mono">DB_URL</span>), so there is nothing to choose here.
            </p>
          {:else}
            <fieldset class="stack tight">
              <p class="label">Where should nebula-sync keep its configuration?</p>
              <label class="check option">
                <input type="radio" bind:group={driver} value="sqlite" />
                <span>
                  <strong>SQLite file</strong>
                  <span class="muted small block">
                    Simplest. One file in the data volume, nothing else to run.
                  </span>
                </span>
              </label>
              <label class="check option">
                <input type="radio" bind:group={driver} value="postgres" />
                <span>
                  <strong>PostgreSQL server</strong>
                  <span class="muted small block">
                    A separate database container or server. The configuration survives anything you
                    do to this container, even deleting its volume.
                  </span>
                </span>
              </label>
            </fieldset>

            {#if driver === 'sqlite'}
              <div>
                <label for="sqlite-path">Database file</label>
                <input id="sqlite-path" class="mono" bind:value={sqlitePath} required />
                <p class="muted small">Keep it on a mounted volume, or it is lost with the container.</p>
              </div>
            {:else}
              <div class="row wrap">
                <label class="check">
                  <input type="radio" bind:group={pgMode} value="fields" /> <span>Fields</span>
                </label>
                <label class="check">
                  <input type="radio" bind:group={pgMode} value="url" /> <span>Connection URL</span>
                </label>
              </div>

              {#if pgMode === 'fields'}
                <div class="grid2">
                  <div>
                    <label for="pg-host">Host</label>
                    <input id="pg-host" bind:value={pg.host} required />
                  </div>
                  <div>
                    <label for="pg-port">Port</label>
                    <input id="pg-port" bind:value={pg.port} inputmode="numeric" required />
                  </div>
                  <div>
                    <label for="pg-db">Database</label>
                    <input id="pg-db" bind:value={pg.database} required />
                  </div>
                  <div>
                    <label for="pg-ssl">TLS</label>
                    <select id="pg-ssl" bind:value={pg.sslmode}>
                      <option value="disable">disable</option>
                      <option value="prefer">prefer</option>
                      <option value="require">require</option>
                      <option value="verify-full">verify-full</option>
                    </select>
                  </div>
                  <div>
                    <label for="pg-user">User</label>
                    <input id="pg-user" bind:value={pg.user} autocomplete="off" required />
                  </div>
                  <div>
                    <label for="pg-password">Password</label>
                    <input id="pg-password" type="password" bind:value={pg.password} autocomplete="off" />
                  </div>
                </div>
              {:else}
                <div>
                  <label for="pg-url">Connection URL</label>
                  <input
                    id="pg-url"
                    class="mono"
                    bind:value={pgUrl}
                    placeholder="postgres://user:password@postgres:5432/nebula_sync?sslmode=disable"
                    required
                  />
                </div>
              {/if}
            {/if}
          {/if}

          {#if testedFor === databaseKey && report !== null}
            <p class="small">
              <span class="pill ok">reachable</span>
              {#if report.existing}
                This database already holds a configuration ({report.instances} Pi-holes,
                {report.users} accounts). It will be used as it is.
              {:else}
                Empty, it will be created and filled in.
              {/if}
            </p>
          {/if}

          <div class="row spread">
            <button type="button" onclick={() => testDatabase()} disabled={busy}>Test connection</button>
            <button type="submit" class="primary" disabled={busy}>{busy ? 'Testing…' : 'Next'}</button>
          </div>
        {:else if step === 'key'}
          {#if defaults?.keyFromEnv}
            <p class="muted">
              The encryption key comes from the environment (<span class="mono">ENCRYPTION_KEY</span>).
              Nothing to do here.
            </p>
          {:else}
            <p class="muted small">
              Pi-hole passwords are encrypted with this key. Lose it and they must be entered again.
              {#if existing}It must be the key this database was created with.{/if}
            </p>

            <fieldset class="stack tight">
              <label class="check">
                <input type="radio" bind:group={keyChoice} value="generated" disabled={existing} />
                <span>Use a newly generated key</span>
              </label>
              <label class="check">
                <input type="radio" bind:group={keyChoice} value="own" />
                <span>Enter my own (64 hex characters or base64)</span>
              </label>
            </fieldset>

            {#if keyChoice === 'generated' && !existing}
              <div class="row">
                <input class="mono" value={encryptionKey} readonly aria-label="Generated key" />
                <button type="button" onclick={copyKey}>{keyCopied ? 'Copied' : 'Copy'}</button>
              </div>
            {:else}
              <input class="mono" bind:value={ownKey} aria-label="Encryption key" autocomplete="off" />
            {/if}

            <label class="check">
              <input type="checkbox" bind:checked={storeKey} />
              <span>
                Save the key in <span class="mono">{defaults?.bootstrapPath}</span>
                <span class="muted small block">
                  Convenient, but it then sits in the same volume as the settings it protects. Untick it
                  to supply <span class="mono">ENCRYPTION_KEY</span> yourself instead; keep a copy
                  either way.
                </span>
              </span>
            </label>
          {/if}

          <div class="row spread">
            <button type="button" onclick={back} disabled={busy}>Back</button>
            <button type="submit" class="primary" disabled={busy}>Next</button>
          </div>
        {:else if step === 'admin'}
          <p class="muted small">The first account. It can create the others.</p>
          <div>
            <label for="admin-user">Username</label>
            <input id="admin-user" bind:value={adminUser} autocomplete="username" required />
          </div>
          <div>
            <label for="admin-password">Password</label>
            <input
              id="admin-password"
              type="password"
              bind:value={adminPassword}
              autocomplete="new-password"
              required
            />
            <p class="muted small">At least {minLength} characters.</p>
          </div>
          <div>
            <label for="admin-confirm">Repeat the password</label>
            <input
              id="admin-confirm"
              type="password"
              bind:value={adminConfirm}
              autocomplete="new-password"
              required
            />
          </div>

          <div class="row spread">
            <button type="button" onclick={back}>Back</button>
            <button type="submit" class="primary">Next</button>
          </div>
        {:else if step === 'pihole'}
          <p class="muted small">
            The primary is copied from; every replica is copied to. You can skip this and add them in the
            console later.
          </p>

          {#snippet instanceFields(key: string, instance: SetupInstance, title: string)}
            <div class="instance stack tight">
              <div class="row spread">
                <strong>{title}</strong>
                {#if checks[key] === 'ok'}
                  <span class="pill ok">signed in</span>
                {:else if checks[key]}
                  <span class="pill bad">failed</span>
                {/if}
              </div>
              <input bind:value={instance.url} placeholder="http://pi.hole" aria-label="{title} url" />
              <div class="row">
                <input
                  type="password"
                  bind:value={instance.password}
                  placeholder="api password"
                  aria-label="{title} password"
                  autocomplete="off"
                />
                <button
                  type="button"
                  class="small"
                  disabled={busy || instance.url.trim() === ''}
                  onclick={() => testPiHole(key, instance)}
                >
                  Test
                </button>
              </div>
              {#if checks[key] && checks[key] !== 'ok'}
                <p class="error small">{checks[key]}</p>
              {/if}
            </div>
          {/snippet}

          {@render instanceFields('primary', primary, 'Primary')}

          {#each replicas as replica, index (index)}
            {@render instanceFields(`replica-${index}`, replica, `Replica ${index + 1}`)}
          {/each}

          <div class="row wrap">
            <button type="button" class="small" onclick={() => replicas.push({ name: '', url: '', password: '' })}>
              Add replica
            </button>
            {#if replicas.length > 0}
              <button type="button" class="small" onclick={() => replicas.pop()}>Remove last</button>
            {/if}
          </div>

          <div class="row spread">
            <button type="button" onclick={back}>Back</button>
            <button type="submit" class="primary">Next</button>
          </div>
        {:else if step === 'sync'}
          <fieldset class="stack tight">
            <label class="check">
              <input type="checkbox" bind:checked={fullSync} />
              <span>
                Full sync
                <span class="muted small block">
                  Copy everything with Teleporter. Untick to choose sections afterwards in the default
                  profile.
                </span>
              </span>
            </label>
            <label class="check">
              <input type="checkbox" bind:checked={runGravity} />
              <span>Run gravity after syncing</span>
            </label>
          </fieldset>

          <div>
            <label for="cron">Schedule (cron)</label>
            <input id="cron" class="mono" bind:value={cron} placeholder="0 * * * *" />
            <p class="muted small">Leave empty to sync only when you press Sync.</p>
          </div>

          <div class="row spread">
            <button type="button" onclick={back}>Back</button>
            <button type="submit" class="primary">Next</button>
          </div>
        {:else if step === 'review'}
          <dl class="review">
            <dt>Database</dt>
            <dd class="mono">{driver === 'sqlite' ? sqlitePath : 'postgres ' + (pgMode === 'fields' ? `${pg.host}:${pg.port}/${pg.database}` : 'by url')}</dd>
            <dt>Encryption key</dt>
            <dd>
              {defaults?.keyFromEnv ? 'from the environment' : storeKey ? 'saved in the bootstrap file' : 'not saved, set ENCRYPTION_KEY'}
            </dd>
            {#if existing}
              <dt>Configuration</dt>
              <dd>kept as it is ({report?.instances} Pi-holes, {report?.users} accounts)</dd>
            {:else}
              <dt>Administrator</dt>
              <dd>{needsAdmin ? adminUser : 'from the environment'}</dd>
              <dt>Primary</dt>
              <dd class="mono">{primary.url || 'later'}</dd>
              <dt>Replicas</dt>
              <dd class="mono">{replicas.filter((r) => r.url.trim()).map((r) => r.url).join(', ') || 'later'}</dd>
              <dt>Sync</dt>
              <dd>
                {fullSync ? 'full' : 'selective'}{runGravity ? ', gravity' : ''}, {cron.trim() || 'manual only'}
              </dd>
            {/if}
          </dl>

          <div class="row spread">
            <button type="button" onclick={back} disabled={busy}>Back</button>
            <button type="submit" class="primary" disabled={busy}>{busy ? 'Setting up…' : 'Finish setup'}</button>
          </div>
        {/if}
      </form>
    {/if}

    <p class="muted small">nebula-sync {defaults?.version ?? app.version}</p>
  </div>
</main>

<style>
  main {
    display: flex;
    justify-content: center;
    min-height: 100vh;
    padding: 2rem 1rem;
  }

  .wizard {
    width: min(600px, 100%);
    align-self: flex-start;
  }

  .tight {
    gap: 0.4rem;
  }

  .block {
    display: block;
  }

  .option {
    align-items: flex-start;
    padding: 0.6rem 0.7rem;
    border: 1px solid var(--border);
    border-radius: var(--radius);
    background: var(--surface-2);
  }

  .steps {
    display: flex;
    flex-wrap: wrap;
    gap: 0.35rem;
    margin: 0;
    padding: 0;
    list-style: none;
    font-size: 0.8rem;
  }

  .steps li {
    padding: 0.15rem 0.55rem;
    border: 1px solid var(--border);
    border-radius: 999px;
    color: var(--muted);
  }

  .steps li.past {
    color: var(--ok);
    border-color: var(--ok);
  }

  .steps li.current {
    color: var(--accent-text);
    background: var(--accent);
    border-color: var(--accent);
  }

  .grid2 {
    display: grid;
    gap: 0.6rem;
    grid-template-columns: repeat(auto-fit, minmax(200px, 1fr));
  }

  .instance {
    padding: 0.6rem 0.7rem;
    border: 1px solid var(--border);
    border-radius: var(--radius);
  }

  .row input {
    flex: 1 1 auto;
    min-width: 0;
  }

  .review {
    display: grid;
    grid-template-columns: max-content 1fr;
    gap: 0.35rem 1rem;
    margin: 0;
  }

  .review dt {
    color: var(--muted);
  }

  .review dd {
    margin: 0;
    overflow-wrap: anywhere;
  }
</style>
