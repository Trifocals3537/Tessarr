import assert from 'node:assert/strict';
import test from 'node:test';

await import('../pkg/server/assets/js/dashboard.js');

function dashboardPrototype() {
    return globalThis.TessarrTorrentDashboard.prototype;
}

function renderRow(torrent, check) {
    const dashboard = Object.create(dashboardPrototype());
    dashboard.state = {fileChecks: {example: check}, expanded: null};
    return dashboard.renderRow({
        category: '',
        info_hash: 'example',
        name: 'Release',
        progress: 1,
        protocol: 'torrent',
        size: 100,
        speed: 0,
        state: 'pausedUP',
        ...torrent,
    }, 0);
}

test('dashboard displays the active failover provider', () => {
    const html = renderRow({
        active_provider: 'torbox-secondary',
        debrid: 'torbox-primary',
    });
    assert.match(html, />torbox-secondary<\/span>/);
    assert.doesNotMatch(html, />torbox-primary<\/span>/);
});

test('dashboard retains the legacy provider fallback', () => {
    const html = renderRow({debrid: 'realdebrid'});
    assert.match(html, />realdebrid<\/span>/);
});

test('early progress is active, and stalled or paused entries have readable states', () => {
    const html = renderRow({state: 'downloading', progress: 0.12});
    assert.match(html, /progress class="queue-active" value="12"/);
    assert.doesNotMatch(html, /queue-error|queue-stalled/);
    assert.match(renderRow({state: 'stalledDL'}), /Stalled/);
    assert.match(renderRow({state: 'pausedDL'}), /Paused/);
    assert.match(renderRow({state: 'error'}), /queue-error/);
    assert.match(renderRow({progress: Infinity}), /value="0"/);
});

test('file checks and transfer completion remain distinct', () => {
    const html = renderRow({protocol: 'nzb'}, {status: 'broken'});
    assert.match(html, /Completed/);
    assert.match(html, /File check failed/);
    assert.match(html, /NZB/);
    assert.doesNotMatch(renderRow({}), /passed|failed|Healthy/i);
    assert.match(renderRow({}, {status: 'stale'}), /Recheck needed/);
});

test('queue values are escaped in both attribute and text positions', () => {
    const value = '"><img src=x>';
    const html = renderRow({name: value, info_hash: value, active_provider: value, category: value, protocol: value, state: value});
    assert.doesNotMatch(html, /<img/);
    assert.match(html, /data-hash="&quot;&gt;&lt;img src=x&gt;"/);
    assert.match(renderRow({state: 'constructor'}), /constructor/);
});

test('refresh keeps only visible selections and details', () => {
    const dashboard = Object.create(dashboardPrototype());
    dashboard.state = {torrents: [{info_hash: 'a'}], selectedEntries: new Set(['a', 'b']), expanded: 'a'};
    dashboard.reconcileSelection();
    assert.deepEqual([...dashboard.state.selectedEntries], ['a']);
    assert.equal(dashboard.state.expanded, 'a');
    dashboard.state.torrents = [];
    dashboard.reconcileSelection();
    assert.equal(dashboard.state.selectedEntries.size, 0);
    assert.equal(dashboard.state.expanded, null);
});

test('removal uses the relative collection route and an explicit provider scope', () => {
    const dashboard = dashboardPrototype();
    const one = {info_hash: 'a&b', category: ''};
    assert.equal(dashboard.removalURL([one], false), 'api/torrents?hashes=a%26b&removeFromDebrid=false');
    assert.equal(dashboard.removalURL([one, {info_hash: 'c'}], true), 'api/torrents?hashes=a%26b%2Cc&removeFromDebrid=true');
    assert.throws(() => dashboard.removalURL([{info_hash: 'a,b'}], false));
});
