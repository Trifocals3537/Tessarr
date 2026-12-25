import test from 'node:test';
import assert from 'node:assert/strict';
import activity from '../pkg/server/assets/js/activity.js';

test('Activity distinguishes missing data, zero usage and elapsed time', () => {
    assert.equal(activity.bytes(null), '—');
    assert.equal(activity.bytes(0), '0 B');
    assert.equal(activity.bytes(1536), '1.5 KiB');
    assert.equal(activity.elapsed(-1), '—');
    assert.equal(activity.elapsed(3601), '1h 0m');
    assert.equal(activity.elapsed(90000), '1d 1h');
});

test('Activity discards a stale log response and limits recent lines', async t => {
    const pending = [];
    t.mock.method(globalThis, 'fetch', url => new Promise(resolve => {
        assert.equal(url, '/debug/logs?tail=1');
        pending.push(body => resolve({ok: true, text: async () => body}));
    }));
    const view = Object.assign(Object.create(activity.Activity.prototype), {
        view: 'logs', renderLines() {},
        refs: {fullLog: {href: '/debug/logs'}, 'refresh-stats': {}, activityUpdated: {}, activityError: {}}
    });
    const first = view.refresh();
    const current = view.refresh();
    pending[1](Array.from({length: 220}, (_, i) => String(i)).join('\r\n') + '\n');
    await current;
    pending[0]('stale');
    await first;
    assert.equal(view.lines.length, 200);
    assert.equal(view.lines[0], '219');
    assert.equal(view.lines.at(-1), '20');
});
