import test from 'node:test';
import assert from 'node:assert/strict';
import settings from '../pkg/server/assets/js/settings-review.js';

const patch = (before, after) => JSON.parse(JSON.stringify(settings.settingsPatch(before, after)));

test('only changed fields are sent, without unrelated defaults or credentials', () => {
    const form = {
        mount: {type: 'none', rclone: {buffer_size: '16M'}},
        debrids: [{name: 'primary', api_key: '__TESSARR_REDACTED__'}],
        usenet: {availability_sample_percent: 10, max_connections: 12}
    };
    const draft = structuredClone(form);
    assert.deepEqual(patch(form, draft), {});
    draft.usenet.availability_sample_percent = 20;
    assert.deepEqual(patch(form, draft), {usenet: {availability_sample_percent: 20}});
    draft.usenet.availability_sample_percent = 10;
    assert.deepEqual(patch(form, draft), {});
});

test('merge patches remove map entries and replace complete arrays, including the last row', () => {
    const form = {custom_folders: {Old: {filters: {name: 'a'}}}, arrs: [{name: 'first'}, {name: 'second'}]};
    const after = {custom_folders: {New: {filters: {name: 'a'}}}, arrs: [{name: 'second'}]};
    assert.deepEqual(patch(form, after), {custom_folders: {Old: null, New: after.custom_folders.New}, arrs: after.arrs});
    assert.deepEqual(patch(after, {...after, arrs: []}), {arrs: []});
    assert.deepEqual(patch({}, JSON.parse('{"__proto__":"field"}')), JSON.parse('{"__proto__":"field"}'));
});

function previewFixture(t) {
    const pending = [];
    globalThis.window = {tessarrUtils: {fetcher: (path, options) => new Promise(resolve => {
        assert.equal(path, '/api/config/preview');
        assert.equal(options.method, 'PATCH');
        pending.push(result => resolve({ok: true, json: async () => result}));
    })}};
    t.after(() => { delete globalThis.window; });
    const refs = {settingsStatus: {}, settingsDetail: {}, settingsBar: {dataset: {}}, saveSettings: {disabled: true}, checkSettings: {hidden: true}};
    const view = Object.assign(Object.create(settings.SettingsReview.prototype), {refs});
    return {view, pending, refs};
}

test('an aborted live preview cannot override the restart warning for a later draft', async t => {
    const {view, pending, refs} = previewFixture(t);
    const first = view.preview('{"log_level":"debug"}');
    view.controller.abort();
    const second = view.preview('{"port":"8383"}');
    pending[1]({restart_required: true});
    await second;
    pending[0]({restart_required: false});
    await first;
    assert.equal(view.restart, true);
    assert.equal(refs.saveSettings.textContent, 'Review restart');
});

test('an unrecognized preview leaves save disabled and offers a retry', async t => {
    const {view, pending, refs} = previewFixture(t);
    const request = view.preview('{"port":"8383"}');
    pending[0]({status: 'success'});
    await request;
    assert.equal(view.restart, undefined);
    assert.equal(refs.saveSettings.disabled, true);
    assert.equal(refs.checkSettings.hidden, false);
});
