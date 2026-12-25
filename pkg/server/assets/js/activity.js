// The stats endpoint returns the collector's last snapshot. Read log tails
// only when requested, and render remote labels and messages as plain text.
const activityViews = new Map([
    ['streams', 'Open streams'], ['providers', 'Provider activity'], ['mount', 'Mount performance'],
    ['system', 'System overview'], ['logs', 'Recent logs']
]);

function activityNode(tag, className, text) {
    const el = document.createElement(tag);
    if (className) el.className = className;
    if (text != null) el.textContent = text;
    return el;
}

function metric(value) {
    return value == null || value === '' ? '—' : value.toLocaleString();
}

function bytes(value) {
    if (!Number.isFinite(value) || value < 0) return '—';
    const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB', 'PiB'];
    const i = Math.min(units.length - 1, Math.floor(Math.log2(Math.max(1, value)) / 10));
    return `${Number((value / 1024 ** i).toFixed(1))} ${units[i]}`;
}

function elapsed(seconds) {
    if (!Number.isFinite(seconds) || seconds < 0) return '—';
    const whole = Math.floor(seconds);
    const minutes = Math.floor(whole / 60);
    if (minutes < 1) return whole + 's';
    if (minutes < 60) return minutes + 'm ' + whole % 60 + 's';
    const hours = Math.floor(minutes / 60);
    return hours < 24 ? hours + 'h ' + minutes % 60 + 'm' : Math.floor(hours / 24) + 'd ' + hours % 24 + 'h';
}

function dateText(value) {
    const d = new Date(value);
    return value && d.getFullYear() > 1 ? d.toLocaleString() : '—';
}

function metrics(title, rows) {
    const block = activityNode('section', 'work-panel');
    if (title) block.append(activityNode('h3', '', title));
    const grid = activityNode('dl', 'activity-grid');
    for (const [label, value, note] of rows) {
        const cell = activityNode('div');
        cell.append(activityNode('dt', 'work-muted', label), activityNode('dd', '', metric(value)));
        if (note) cell.append(activityNode('dd', 'work-muted', note));
        grid.append(cell);
    }
    block.append(grid);
    return block;
}

function activityRow(title, subtitle, value, icon) {
    const row = activityNode('div', 'activity-row work-row');
    if (icon) {
        const glyph = activityNode('i', 'bi bi-' + icon);
        glyph.setAttribute('aria-hidden', 'true');
        row.append(glyph);
    }
    const label = activityNode('div', 'activity-copy');
    label.append(activityNode('strong', '', title));
    if (subtitle) label.append(activityNode('p', 'work-muted', subtitle));
    row.append(label);
    if (value != null) row.append(activityNode('span', 'activity-value', value));
    return row;
}

function activityButton(label, action, danger = false) {
    const button = activityNode('button', 'app-button' + (danger ? ' work-danger' : ''), label);
    button.type = 'button';
    button.addEventListener('click', action);
    return button;
}

class Activity {
    constructor() {
        this.refs = Object.fromEntries(Array.from(document.querySelectorAll('.activity [id], #refresh-stats'), el => [el.id, el]));
        this.running = new Set();
        this.results = new Map();
        this.lines = [];
        const r = this.refs;
        r['refresh-stats'].addEventListener('click', () => this.refresh());
        r.logSource.addEventListener('change', () => this.open());
        r.logFilter.addEventListener('input', () => this.renderLines());
        r.cancelCache.addEventListener('click', () => r.cacheReview.close());
        r.confirmCache.addEventListener('click', () => this.runCache());
        window.addEventListener('hashchange', () => this.open());
        this.open();
        setInterval(() => {
            if (!document.hidden && this.view !== 'logs' && !this.controller && !r.cacheReview.open &&
                !r.activityBody.contains(document.activeElement) && !this.running.size) this.refresh();
        }, 30000);
    }

    open() {
        const hash = location.hash.slice(1);
        this.view = activityViews.has(hash) ? hash : 'streams';
        const r = this.refs;
        for (const link of r.activityTabs.querySelectorAll('a')) {
            if (link.hash === '#' + this.view) link.setAttribute('aria-current', 'location');
            else link.removeAttribute('aria-current');
        }
        r.activityHeading.textContent = activityViews.get(this.view);
        r.activityBody.replaceChildren();
        r.activityLogs.hidden = this.view !== 'logs';
        r.activityBody.hidden = this.view === 'logs';
        r.nzbAdmissions.hidden = r.activityResult.hidden = r.activityError.hidden = true;
        r.cacheReview.close();
        r.fullLog.href = window.urlBase + 'debug/logs' + (r.logSource.value === 'rclone' ? '/rclone' : '');
        r.logLines.replaceChildren();
        r.logCount.textContent = '';
        this.lines = [];
        this.lastUpdate = '';
        this.refresh();
    }

    async refresh() {
        this.controller?.abort();
        const controller = this.controller = new AbortController();
        const r = this.refs;
        const logs = this.view === 'logs';
        r.activityUpdated.textContent = this.lastUpdate ? 'Refreshing…' : 'Loading…';
        r['refresh-stats'].disabled = true;
        try {
            const res = await fetch(logs ? r.fullLog.href + '?tail=1' : window.urlBase + 'debug/stats',
                {signal: controller.signal, cache: 'no-store'});
            if (!res.ok || res.redirected) throw new Error();
            const data = logs ? await res.text() : await res.json();
            if (controller.signal.aborted) return;
            if (logs) {
                this.lines = data.split(/\r?\n/).filter(Boolean).slice(-200).reverse();
                this.renderLines();
            } else {
                if (!data?.system || !data.active_streams) throw new Error();
                this.stats = data;
                this.render();
            }
            r.activityError.hidden = true;
            this.lastUpdate = new Date().toLocaleTimeString();
        } catch {
            if (controller.signal.aborted) return;
            r.activityError.hidden = false;
            r.activityError.textContent = (logs ? 'Could not read this log.' : 'Activity data unavailable.') +
                (this.lastUpdate ? ' Showing the last response.' : '') + ' Try Refresh.';
        } finally {
            if (this.controller === controller) {
                this.controller = null;
                r['refresh-stats'].disabled = false;
                r.activityUpdated.textContent = this.lastUpdate ? 'Fetched ' + this.lastUpdate : '';
            }
        }
    }

    render() {
        const r = this.refs;
        const stats = this.stats;
        const expanded = new Set(Array.from(r.activityBody.querySelectorAll('details[open]'), el => el.dataset.key));
        r.streamCount.hidden = false;
        r.streamCount.textContent = stats.active_streams.count ?? 0;
        const panels = this[this.view](stats);
        r.activityBody.replaceChildren(...panels);
        for (const el of r.activityBody.querySelectorAll('details')) el.open = expanded.has(el.dataset.key);
        r.nzbAdmissions.hidden = this.view !== 'system';
        if (!r.nzbAdmissions.hidden) window.TessarrNZBAdmissions.update(stats.nzb_admission);
    }

    streams(stats) {
        const list = activityNode('div', 'work-list');
        for (const s of stats.active_streams.streams || []) {
            const protocol = s.source === 'nzb' ? 'Usenet' : s.source === 'torrent' ? 'Torrent' : s.source;
            const row = activityRow(s.entry_name || s.file_name, [protocol, s.debrid, bytes(s.file_size)].filter(Boolean).join(' · '),
                elapsed(Date.now() / 1000 - s.started_at), 'play-circle');
            const details = activityNode('details', 'stream-row');
            details.dataset.key = s.id;
            const summary = activityNode('summary');
            summary.append(...row.childNodes);
            summary.className = row.className;
            details.append(summary, activityNode('div', 'work-details work-stack'));
            details.lastChild.append(activityNode('p', 'stream-file', s.file_name),
                activityNode('p', 'work-muted', [s.client, 'Opened ' + dateText(s.started_at * 1000),
                    'Last activity ' + dateText(s.last_active * 1000)].filter(Boolean).join(' · ')));
            list.append(details);
        }
        if (!list.childElementCount) list.append(activityNode('p', 'work-empty', 'No open streams in this snapshot.'));
        const panels = [list];
        const session = stats.stream_sessions;
        if (session) panels.push(metrics('Stream sessions since startup', [
            ['Opened', session.sessions_opened], ['Reused reads', session.reused_reads],
            ['Read stalls', session.read_stalls], ['HTTP resumes', session.http_resume_successes,
                metric(session.http_resume_attempts) + ' attempts']
        ]));
        const failover = stats.stream_failover;
        if (failover) panels.push(metrics('Provider failover', [
            ['Attempts', failover.attempts], ['Successful', failover.successes], ['Exhausted', failover.exhausted],
            ['Open file circuits', failover.open_file_circuits]
        ]));
        return panels;
    }

    providers(stats) {
        const panels = [];
        const services = stats.debrids || [];
        if (services.length) {
            const library = services[0].library || {};
            panels.push(activityNode('p', 'work-muted', `All debrid services · ${metric(library.total)} torrents · ${metric(library.active_links)} active links`));
            const list = activityNode('div', 'work-list');
            for (const service of services) {
                const p = service.profile || {};
                const accounts = service.accounts || [];
                const card = activityNode('div');
                const row = activityRow(p.name || 'Debrid', [p.type, accounts.length === 1 ? '1 account' : accounts.length + ' accounts', metric(p.points) + ' points'].filter(Boolean).join(' · '),
                    null, 'cloud');
                row.append(this.speedControl('debrid', p.name, service.speed_test_result));
                card.append(row);
                const detail = activityNode('details', 'provider-accounts');
                detail.dataset.key = p.name;
                detail.append(activityNode('summary', 'work-link', 'Account details'));
                detail.append(activityNode('p', 'work-muted', [p.username, 'Expires ' + dateText(p.expiration)].filter(Boolean).join(' · ')));
                for (const [i, a] of accounts.entries()) {
                    detail.append(activityRow(a.username || 'Account ' + (i + 1),
                        'Daily usage ' + bytes(a.traffic_used) + ' · Expires ' + dateText(a.expiration),
                        a.disabled ? 'Disabled' : a.in_use ? 'In use' : 'Idle'));
                }
                card.append(detail);
                list.append(card);
            }
            panels.push(list);
        }
        if (stats.usenet) {
            const {pool = {}, buffers = {}, providers = []} = stats.usenet;
            panels.push(metrics('Usenet', [
                ['In use', pool.active, metric(pool.max_connections) + ' maximum'], ['Idle', pool.idle],
                ['Connections', pool.total_created], ['Buffers in use', bytes(buffers.memory_in_use), bytes(buffers.memory_allocated) + ' allocated']
            ]));
            const list = activityNode('div', 'work-list');
            for (const p of providers || []) {
                const row = activityRow(p.host, `${p.ssl ? 'TLS' : 'Plain'} · ${metric(p.active)} of ${metric(p.max_connections)} in use`, null, 'hdd-network');
                row.append(this.speedControl('nntp', p.host, p.speed_test));
                list.append(row);
            }
            if (list.childElementCount) panels.push(list);
        }
        return panels.length ? panels : [activityNode('p', 'work-panel work-empty', 'No providers reported.')];
    }

    speedControl(protocol, provider, recorded) {
        const key = protocol + '/' + provider;
        const controls = activityNode('div', 'speed-controls');
        const output = activityNode('span', 'work-muted');
        output.setAttribute('role', 'status');
        const button = activityButton('Test speed', async () => {
            if (this.running.has(key)) return;
            this.running.add(key);
            draw();
            try {
                const res = await window.fetcher('debug/speedtest', {method: 'POST', body: JSON.stringify({protocol, provider})});
                if (!res.ok) throw new Error();
                this.results.set(key, await res.json());
            } catch { this.results.set(key, {error: 'Test failed. Try again.'}); }
            finally {
                this.running.delete(key);
                if (controls.isConnected) draw();
                else if (this.view === 'providers' && this.stats && !this.controller) this.render();
            }
        });
        const draw = () => {
            const result = this.results.get(key) || recorded;
            button.disabled = this.running.has(key) || !provider;
            if (this.running.has(key)) output.textContent = 'Testing…';
            else if (result) {
                output.textContent = result.error || `${Number(result.speed_mbps || 0).toFixed(1)} MiB/s · ${metric(result.latency_ms)} ms`;
                if (result.tested_at) output.append(activityNode('small', '', dateText(result.tested_at)));
            }
        };
        controls.append(output, button);
        draw();
        return controls;
    }

    mount({mount: m}) {
        const note = message => [activityNode('p', 'work-panel work-empty', message)];
        if (!m) return note('Mount statistics unavailable.');
        if (!m.enabled) return note('Mounting is off.');
        if (!m.ready || m.error || !m.detail) return note(m.error || 'The mount is not ready.');
        const d = m.detail;
        if (m.type === 'dfs') {
            const rate = v => Number.isFinite(v) ? (100 * v).toFixed(1) + '%' : '—';
            const actions = activityNode('div', 'work-between');
            actions.append(activityNode('h3', '', 'DFS cache'));
            const buttons = activityNode('div', 'app-actions');
            for (const op of ['cleanup', 'purge']) {
                const button = activityButton(op === 'cleanup' ? 'Run cleanup' : 'Purge cache…', () => this.reviewCache(op), op === 'purge');
                button.disabled = this.running.has('cache');
                buttons.append(button);
            }
            actions.append(buttons);
            return [metrics('DFS · Mounted', [
                ['Open files', d.active_files, metric(d.total_files) + ' total'], ['Cache hit rate', rate(d.cache_cache_hit_rate),
                    metric(d.cache_cache_hits) + ' hits · ' + metric(d.cache_cache_misses) + ' misses'],
                ['Disk used', bytes(d.cache_total_size), rate(d.cache_utilization) + ' of ' + bytes(d.cache_max_size)],
                ['Download speed', bytes(d.cache_download_speed) + '/s', metric(d.cache_active_downloads) + ' active']
            ]), actions, metrics('', [
                ['Cached items', d.cache_item_count, metric(d.cache_active_item_count) + ' active'],
                ['Downloaded', bytes(d.cache_total_downloaded)], ['Circuit breakers', d.cache_circuit_breakers],
                ['Pending reads', d.cache_pending_reads, Number.isFinite(d.cache_read_wait_average_ms) ?
                    d.cache_read_wait_average_ms.toFixed(1) + ' ms average wait' : '']
            ])];
        }
        const c = d.core || {};
        const panels = [metrics(m.type === 'rclone' ? 'Rclone' : 'External mount', [
            ['Version', d.version?.version, [d.version?.arch, d.version?.os].filter(Boolean).join(' ')],
            ['Transferred', bytes(c.bytes), bytes(c.speed) + '/s'], ['Transfers', c.transfers, metric(c.errors) + ' errors'],
            ['Checks', c.checks, metric(c.totalChecks) + ' total'], ['Elapsed', elapsed(c.elapsedTime), elapsed(c.transferTime) + ' transferring'],
            ['Memory', bytes(d.memory?.Sys), bytes(d.memory?.TotalAlloc) + ' allocated over time'],
            ['Bandwidth', d.bandwidth?.rate === 'off' ? 'Unlimited' : d.bandwidth?.rate, bytes(d.bandwidth?.bytesPerSecond) + '/s']
        ])];
        if (c.transferring?.length) {
            const list = activityNode('div', 'work-list');
            for (const f of c.transferring) list.append(activityRow(f.name, bytes(f.bytes) + ' of ' + bytes(f.size),
                bytes(f.speed) + '/s · ' + elapsed(f.eta) + ' left'));
            panels.push(list);
        }
        return panels;
    }

    reviewCache(op) {
        const r = this.refs;
        const d = this.stats.mount.detail;
        this.cacheAction = op;
        const purge = op === 'purge';
        r.cacheTitle.textContent = purge ? 'Purge the DFS cache?' : 'Run DFS cache cleanup?';
        r.cacheSize.textContent = metric(d.cache_item_count) + ' cached items · ' + bytes(d.cache_total_size) + ' on disk';
        r.cacheEffect.textContent = purge ?
            'Remove cached disk files that are not in use. Open files are skipped. Other files may need to download again.' :
            'Apply the configured cache cleanup policy now. Eligible cached files may be removed.';
        r.confirmCache.textContent = purge ? 'Purge cache' : 'Run cleanup';
        r.cacheReview.showModal();
    }

    async runCache() {
        const r = this.refs;
        const op = this.cacheAction;
        if (!r.cacheReview.open || this.running.has('cache') || !['cleanup','purge'].includes(op)) return;
        r.cacheReview.close();
        this.running.add('cache');
        this.render();
        let message;
        try {
            const res = await window.fetcher('api/mount/cache/' + op, {method: 'POST'});
            if (!res.ok) throw new Error();
            const {cache} = await res.json();
            message = [metric(cache[op + '_removed_items']) + ' removed', bytes(cache[op + '_freed_bytes']) + ' freed',
                metric(cache[op + '_warning_count']) + ' warnings'];
            if (op === 'purge') message.push(metric(cache.purge_skipped_busy_items) + ' busy items skipped');
        } catch { message = ['Cache action could not be confirmed. Check the logs before retrying.']; }
        finally {
            this.running.delete('cache');
            if (this.view === 'mount') {
                r.activityResult.textContent = message.join(' · ');
                r.activityResult.hidden = false;
                this.render();
                this.refresh();
            }
        }
    }

    system(stats) {
        const s = stats.system;
        const repair = stats.repair || {};
        const torrent = stats.torrent_admission || {};
        return [metrics('Runtime', [
            ['Uptime', elapsed(s.uptime_seconds), 'Started ' + metric(s.start_time)],
            [s.process_rss_mb ? 'Process memory' : 'Go memory', s.process_rss_mb || s.memory_used, 'Go runtime ' + metric(s.memory_used)],
            ['Goroutines', s.goroutines, metric(s.gc_cycles) + ' GC cycles'],
            ['CPUs', s.num_cpu, [s.os, s.arch, s.go_version].filter(Boolean).join(' · ')],
            ['Heap allocated', s.heap_alloc_mb], ['Heap in use', s.heap_inuse_mb],
            ['Heap released', s.heap_released_mb], ['Reserved address space', s.sys_mb]
        ]), metrics('Library and queue', [
            ['Library entries', stats.storage?.total_entries, 'Database ' + bytes(stats.storage?.db_size)],
            ['Active downloads', stats.queue?.active, metric(stats.queue?.pending) + ' pending'],
            ['Arr services', stats.arrs?.count, stats.arrs?.names?.join(' · ')],
            ['Repair', repair.active ? 'Running' : repair.enabled ? 'Scheduled' : 'Off',
                metric(repair.health?.broken ?? 0) + ' broken · ' + metric(repair.health?.healthy ?? 0) + ' healthy']
        ]), metrics('Torrent admission', [
            ['Content rejections', torrent.content_rejections], ['Suppressed submissions', torrent.suppressed_submissions],
            ['Active cooldowns', torrent.active_cooldowns], ['Cooldown duration', elapsed(torrent.cooldown_seconds)]
        ])];
    }

    renderLines() {
        const r = this.refs;
        const query = r.logFilter.value.trim().toLowerCase();
        const rows = this.lines.filter(line => line.toLowerCase().includes(query));
        r.logCount.textContent = `${rows.length} of ${this.lines.length} lines`;
        r.logLines.replaceChildren(...rows.map(line => activityNode('li', '', line)));
        if (!rows.length) r.logLines.append(activityNode('li', 'work-empty', this.lines.length ? 'No matching lines.' : 'No recent log lines.'));
        r.logLines.scrollTop = 0;
    }
}

if (typeof module !== 'undefined') module.exports = {Activity, bytes, elapsed};
if (typeof document !== 'undefined') document.addEventListener('DOMContentLoaded', () => { window.activity = new Activity(); });
