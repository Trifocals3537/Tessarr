import test from 'node:test';
import assert from 'node:assert/strict';
import DownloadManager from '../pkg/server/assets/js/download.js';
import FileBrowser from '../pkg/server/assets/js/browse.js';

function addFixture() {
    const manager = Object.create(DownloadManager.prototype);
    manager.files = [];
    manager.refs = {
        magnetURI: {value: ''}, nzbURL: {value: ''}, arr: {value: 'Series'}, downloadAction: {value: 'symlink'},
        downloadFolder: {value: ''}, skipMultiSeason: {checked: true}, rmTrackerUrls: {checked: true},
        downloadUncached: {checked: false}, debrid: {value: 'preferred'}, downloadForm: {dataset: {maxFile: 100}}
    };
    manager.render = manager.renderFiles = () => {};
    manager.result = (...args) => { manager.notice = args; };
    return manager;
}

test('mixed drop and partial retry follow the multipart handler order', () => {
    const manager = addFixture();
    const upload = name => new File(['test'], name);
    manager.stage(['a.nzb', 'b.torrent', 'c.NZB', 'ignore.txt'].map(upload));
    manager.refs.magnetURI.value = ' first \n \nsecond';
    manager.refs.nzbURL.value = 'link';
    const items = manager.items();
    assert.deepEqual(items.map(i => i.url || i.file.name), ['first','second','b.torrent','link','a.nzb','c.NZB']);
    const post = manager.payload(items);
    assert.equal(post.get('debrid'), 'preferred');
    assert.equal(post.get('skipMultiSeason'), 'true');
    assert.equal(post.get('rmTrackerUrls'), 'true');
    assert.equal(post.get('urls'), 'first\nsecond');
    assert.deepEqual(post.getAll('nzbFiles').map(f => f.name), ['a.nzb', 'c.NZB']);
    assert.throws(() => manager.applyResults(items, []));
    assert.equal(manager.items().length, 6);
    manager.applyResults(items, items.map((_, i) => ({status: [3, 5].includes(i) ? 'error' : 'started'})));
    assert.deepEqual(manager.items().map(i => i.url || i.file.name), ['link', 'c.NZB']);
    const retry = manager.payload(manager.items());
    for (const key of ['debrid','rmTrackerUrls','downloadUncached','urls','files']) assert.equal(retry.has(key), false);
});

test('category choice reflects the server provider override without losing the draft', () => {
    const manager = addFixture();
    manager.refs.arrOptions = {options: [{value: 'Series', dataset: {provider: 'forced'}}]};
    manager.refs.categoryProvider = {};
    manager.syncProvider();
    assert.equal(manager.refs.debrid.hidden, true);
    assert.match(manager.refs.categoryProvider.textContent, /forced/);
    assert.equal(manager.payload([{source:'torrent', url:'hash'}]).has('debrid'), false);
    manager.refs.arr.value = '';
    manager.syncProvider();
    assert.equal(manager.refs.debrid.hidden, false);
    assert.equal(manager.refs.debrid.value, 'preferred');
});

test('library deletion review cannot target another page or a file', () => {
    const browser = Object.create(FileBrowser.prototype);
    const row = {name:'entry', can_delete:true, info_hash:'hash'};
    const file = {name:'name', info_hash:'hash'};
    browser.entries = [row, file];
    for (const entries of [[], [{...row}], [file], [row, file]]) browser.reviewRemoval(entries);
    assert.equal(browser.targets, undefined);
});
