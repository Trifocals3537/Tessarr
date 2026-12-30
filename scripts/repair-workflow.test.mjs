import assert from 'node:assert/strict';
import test from 'node:test';

globalThis.window = {urlBase: '/gateway/'};
await import('../pkg/server/assets/js/repair.js');
await import('../pkg/server/assets/js/dashboard.js');

function fixture() {
    const manager = Object.create(window.RepairManager.prototype);
    const row = {
        entry_name: 'Movie #1', owner_info_hash: 'first', status: 'broken', replacement_revision: 'review-1',
        last_checked_at: '2026-01-01T12:00:00Z',
        broken_files: [{file_name: 'movie.mkv', arr_name: 'Movies', arr_file_id: 11}]
    };
    const dialog = {open:true, close() { this.open = false; }};
    const fields = {replacementDialog:dialog};
    globalThis.document = {getElementById: id => fields[id]};
    const sent = [];
    const errors = [];
    Object.assign(manager, {
        api: '/gateway/api', pending: new Set(), entries:[row], review:[row], latestStatus:{enabled:true},
        fetchJSON: async () => [structuredClone(row)], post: async (url,body) => sent.push({url,body}),
        dialogError: (_, message) => errors.push(message), updateControls() {}, loadBroken() {}, loadStatus() {}, toast() {}
    });
    return {manager, row, fields, sent, errors};
}

test('replacement requires an exact active name, current broken evidence and a linked Arr file', () => {
    const {manager, row} = fixture();
    const ineligible = [
        {dirty:true}, {archived:true}, {cleared:true}, {status:'repairing'}, {status:'healthy'},
        {entry_name:''}, {entry_name:' '}, {entry_name:' other '}, {broken_files:[]}, {replacement_revision:''},
        {broken_files:[{arr_file_id:11}]}, {broken_files:[{arr_name:'Movies'}]}
    ].map(update => ({...row, ...update}));
    manager.entries.push(...ineligible);
    assert.deepEqual(manager.eligibleEntries(), [row]);
    manager.pending.add(row.entry_name);
    assert.deepEqual(manager.eligibleEntries(), []);
});

test('replacement binds each reviewed name to its server revision and excludes newly eligible entries', async () => {
    const {manager, row, sent, fields} = fixture();
    manager.fetchJSON = async () => [structuredClone(row), {...row, entry_name:'Other'}];
    await manager.replaceEntries();
    assert.deepEqual(sent, [{url:'/gateway/api/repair/fix/reviewed',body:{reviews:{[row.entry_name]:'review-1'}}}]);
    assert.equal(fields.replacementDialog.open, false);
});

test('empty, changed, dismissed and stale replacement reviews send no request to fix', async () => {
    const {manager, row, sent, fields, errors} = fixture();
    manager.review = [];
    await manager.replaceEntries();
    manager.review = [row];
    for (const change of [{dirty:true}, {replacement_revision:'rechecked'}, {owner_info_hash:'other'}, {broken_files:[{arr_name:'Movies',arr_file_id:99}]}]) {
        manager.fetchJSON = async () => [{...row,...change}];
        await manager.replaceEntries();
    }
    assert.equal(errors.length,4);
    manager.fetchJSON = async () => { fields.replacementDialog.close(); return [row]; };
    await manager.replaceEntries();
    assert.equal(sent.length,0);
});

test('a server conflict keeps the review open and never retries by name', async () => {
    const {manager, fields, errors} = fixture();
    const requests = [];
    manager.post = async url => { requests.push(url); throw new Error('Files changed. Review again.'); };
    await manager.replaceEntries();
    assert.deepEqual(requests, ['/gateway/api/repair/fix/reviewed']);
    assert.equal(fields.replacementDialog.open, true);
    assert.deepEqual(errors, ['Files changed. Review again.']);
});

test('library and media rechecks send explicit independent scopes', () => {
    const {manager,fields} = fixture();
    Object.assign(fields,{
        checkScope:{value:'library'}, runAutoRepair:{checked:false}, runProtocol:{value:'nzb'},
        runIgnoreLastChecked:{checked:true},runUnrestrictLink:{checked:true},
        recheckArr:{value:'Movies'},recheckMediaId:{value:' 123 '}
    });
    assert.deepEqual(manager.runRequest(),['/repair/run',{
        auto_repair:false, protocol:'nzb', ignore_last_checked:true, unrestrict_link:false
    }]);
    fields.checkScope.value = 'media';
    assert.deepEqual(manager.runRequest(),['/repair/recheck/media',{arr:'Movies',media_id:'123',fix:false}]);
    fields.runAutoRepair.checked = true;
    assert.equal(manager.runRequest()[1].fix,true);
    fields.recheckMediaId.value = ' ';
    assert.throws(() => manager.runRequest(),/media ID/);
});

test('dirty, undated and overdue checks stay distinct from verified success', () => {
    const {manager,row} = fixture();
    const passed = {...row,status:'healthy'};
    assert.equal(manager.checkStatus(passed),'healthy');
    assert.equal(manager.checkStatus({...passed,last_checked_at:'0001-01-01T00:00:00Z'}),'stale');
    assert.equal(manager.checkStatus({...passed,next_check_due_at:'2001-01-01T00:00:00Z'}),'stale');
    assert.equal(manager.checkStatus({...row,dirty:true}),'stale');
    manager.pending.add(row.entry_name);
    assert.equal(manager.checkStatus(row),'repairing');
});

test('partial checks show grouped reasons and confirmed failures without offering replacement', () => {
    const {manager, row} = fixture();
    document.createElement = tag => ({
        tag, dataset:{}, children:[], append(...nodes) { this.children.push(...nodes); }, addEventListener() {},
        set innerHTML(_) { assert.fail('file names must be plain text'); }
    });
    const text = node => [node.textContent, ...node.children.map(text)].join(' ');
    const render = h => {
        const detail = document.createElement('div');
        assert.equal(manager.checkStatus(h), 'incomplete');
        manager.issueDetails(detail, h, 'incomplete');
        assert.doesNotMatch(text(detail), /Review replacement|Check by media ID|Find PAR2/);
        return text(detail);
    };
    const partial = {...row, dirty:true, dirty_reason:'read_failure:timeout', failure_reason:'hoster_unavailable',
        broken_files:[{...row.broken_files[0], reason:'hoster_unavailable'}],
        incomplete_files:['<slow>', 'other', 'unverified'], incomplete_reason:'check_timeout',
        incomplete_reasons:{unverified:'failed_range_check_incomplete'}};
    const message = render(partial);
    assert.match(message, /entry check ran out of time.*2 files.*<slow> · other/);
    assert.match(message, /could not verify all the bytes.*1 file.*unverified/);
    assert.match(message, /movie.mkv.*hoster_unavailable/);
    assert.match(message, /Recheck entry/);
    const unknown = {...partial, status:'unknown', broken_files:[], incomplete_files:['one'], incomplete_reasons:{}};
    assert.match(render({...unknown, incomplete_reason:'failed_range_evidence_unavailable'}), /range was not recorded/);
    assert.match(render({...unknown, incomplete_reason:'failed_range_evidence_incomplete'}), /Only some failed playback ranges/);
    assert.match(render({...unknown, incomplete_reason:undefined}), /Recheck this entry for details/);
});

test('Needs attention includes inconclusive checks while the review list stays broken-only', async () => {
    const {manager,row,fields} = fixture();
    Object.assign(fields, {issueTitle:{}, attentionNotice:{}, brokenCountBadge:{}});
    delete manager.loadBroken;
    const partial = {entry_name:'partial', status:'unknown', dirty:true, incomplete_reason:'probe_timeout'};
    Object.assign(manager, {section:'attention', listRevision:0, showPage() {}, fetchJSON:async url => {
        assert.match(url, /include_incomplete=true/);
        return [partial, {entry_name:'waiting',status:'unknown',dirty:true}, row];
    }});
    await manager.loadBroken();
    assert.deepEqual(manager.entries, [row, partial]);
    assert.deepEqual(manager.eligibleEntries(), [row]);
    assert.equal(fields.brokenCountBadge.textContent, 1);
});

test('Needs attention refreshes when a background check finishes with unchanged totals', async t => {
    const {manager} = fixture();
    delete manager.loadStatus;
    let refreshes = 0;
    Object.assign(manager, {
        section:'attention', statusRevision:0, renderStatus() {},
        loadBroken() { refreshes++; }
    });
    t.after(() => clearTimeout(manager.statusTimer));
    async function poll(processed) {
        manager.fetchJSON = async () => ({
            health_counts:{broken:1, unknown:2}, event_queue:{processed}
        });
        await manager.loadStatus();
    }
    await poll(0);
    assert.equal(refreshes, 0, 'opening the panel already loads the list');
    await poll(1);
    assert.equal(refreshes, 1, 'an unknown entry can now have an incomplete reason');
    await poll(1);
    assert.equal(refreshes, 1, 'unchanged polls should not reload the list');
    await poll(3);
    assert.equal(refreshes, 2, 'several completions need just one refresh');
    manager.section = 'history';
    await poll(4);
    assert.equal(refreshes, 2, 'do not reload an inactive panel');
});

test('queue uses the verified name in the repair fragment and preserves the base path', () => {
    window.tessarrUtils = {joinURL:(base,path) => base+path};
    const dashboard = Object.create(globalThis.TessarrTorrentDashboard.prototype);
    const html = dashboard.renderDetails({info_hash:'id',state:'pausedUP',name:'Display'},0,
        {entry:'A + B / #1',status:'broken'});
    assert.match(html, /href="\/gateway\/repair#entry=A\+%2B\+B\+%2F\+%231"/);
});
