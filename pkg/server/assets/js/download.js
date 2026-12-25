// Keep both source drafts in memory. The add endpoint returns results in
// collection order (torrent links, torrent files, NZB links, NZB files).
class DownloadManager {
    constructor() {
        this.refs = Object.fromEntries(Array.from(document.querySelectorAll('#downloadForm, #downloadForm [id]'),
            node => [node.id, node]));
        const r = this.refs;
        this.files = [];
        this.source = r.downloadForm.dataset.source;
        this.preferences = {
            downloadCategory: r.arr, downloadAction: r.downloadAction,
            downloadUncached: r.downloadUncached, rmTrackerUrls: r.rmTrackerUrls, downloadFolder: r.downloadFolder
        };
        for (const [key, input] of Object.entries(this.preferences)) {
            if (input.disabled) continue;
            try {
                const value = localStorage.getItem(key);
                if (value !== null) {
                    if (input.type === 'checkbox') input.checked = value === 'true';
                    else if (!input.options || Array.from(input.options).some(o => o.value === value)) input.value = value;
                }
            } catch { /* Browser storage is optional. */ }
            input.addEventListener('change', () => {
                try { localStorage.setItem(key, input.type === 'checkbox' ? String(input.checked) : input.value); } catch {}
            });
        }
        const url = new URL(window.location.href);
        const magnet = url.searchParams.get('magnet');
        if (magnet) {
            this.source = 'torrent';
            r.magnetURI.value = magnet;
            url.searchParams.delete('magnet');
            history.replaceState({}, '', url);
        }
        r.arr.addEventListener('input', () => this.syncProvider());
        this.syncProvider();
        this.tabs = r.addFields.querySelectorAll('[data-source]');
        for (const tab of this.tabs) {
            tab.addEventListener('click', () => {
                this.source = tab.dataset.source;
                this.render();
            });
        }
        r.downloadForm.addEventListener('submit', event => this.handleSubmit(event));
        for (const field of [r.magnetURI, r.nzbURL]) field.addEventListener('input', () => this.render());
        for (const field of [r.torrentFiles, r.nzbFile]) {
            field.addEventListener('change', () => {
                this.stage(field.files);
                field.value = '';
            });
        }
        const form = r.downloadForm;
        form.addEventListener('dragover', e => {
            if (!e.dataTransfer.types.includes('Files')) return;
            e.preventDefault();
            form.classList.toggle('dragging', !this.busy);
        });
        form.addEventListener('dragleave', e => {
            if (!form.contains(e.relatedTarget)) form.classList.remove('dragging');
        });
        form.addEventListener('drop', e => {
            if (!e.dataTransfer.types.includes('Files')) return;
            e.preventDefault();
            form.classList.remove('dragging');
            if (!this.busy) this.stage(e.dataTransfer.files);
        });
        this.render();
    }

    syncProvider() {
        const r = this.refs;
        const provider = Array.from(r.arrOptions.options).find(o => o.value === r.arr.value.trim())?.dataset.provider;
        r.debrid.hidden = !!provider;
        r.categoryProvider.hidden = !provider;
        r.categoryProvider.textContent = provider ? `${provider} · Set by category` : '';
    }

    stage(files) {
        const added = [];
        let rejected = 0;
        for (const file of files) {
            const source = /\.torrent$/i.test(file.name) ? 'torrent' : /\.nzb$/i.test(file.name) ? 'usenet' : '';
            if (!source || file.size > Number(this.refs.downloadForm.dataset.maxFile)) {
                rejected++;
                continue;
            }
            added.push({file, source});
        }
        this.files.push(...added);
        if (added.length && !added.some(item => item.source === this.source)) this.source = added[0].source;
        if (rejected) this.result(`Skipped ${rejected} files. Choose .torrent or .nzb files up to ${Number(this.refs.downloadForm.dataset.maxFile) / 1048576} MiB each.`, true);
        this.renderFiles();
        this.render();
    }

    renderFiles() {
        const list = this.refs.stagedFiles;
        list.hidden = !this.files.length;
        list.replaceChildren(...this.files.map(({file}, index) => {
            const row = document.createElement('li');
            const name = document.createElement('span');
            name.textContent = file.name;
            const remove = document.createElement('button');
            remove.type = 'button';
            remove.className = 'work-link';
            remove.textContent = 'Remove';
            remove.setAttribute('aria-label', `Remove ${file.name}`);
            remove.addEventListener('click', () => {
                this.files.splice(index, 1);
                this.renderFiles();
                this.render();
                (list.children[Math.min(index, list.children.length - 1)]?.lastChild ||
                    (this.source === 'torrent' ? this.refs.torrentFiles : this.refs.nzbFile)).focus();
            });
            row.append(name, remove);
            return row;
        }));
    }

    items() {
        const links = (source, field) => field.value.split('\n').map(s => s.trim()).filter(Boolean)
            .map(url => ({url, source}));
        return [
            ...links('torrent', this.refs.magnetURI),
            ...this.files.filter(f => f.source === 'torrent'),
            ...links('usenet', this.refs.nzbURL),
            ...this.files.filter(f => f.source === 'usenet')
        ];
    }

    render() {
        const r = this.refs;
        const items = this.items();
        const torrents = items.filter(item => item.source === 'torrent').length;
        const nzbs = items.length - torrents;
        const torrent = this.source === 'torrent';
        for (const tab of this.tabs) tab.setAttribute('aria-pressed', String(tab.dataset.source === this.source));
        r.torrentInput.hidden = !torrent;
        r.usenetInput.hidden = torrent;
        r.torrentProvider.hidden = r.uncachedOption.hidden = r.trackerOption.hidden = !torrent && !torrents;
        r.usenetProvider.hidden = torrent && !nzbs;
        for (const [element, count] of [[r.torrentCount, torrents], [r.usenetCount, nzbs]]) {
            element.hidden = !count;
            element.textContent = count;
        }
        const counts = [torrents && `${torrents} torrent${torrents === 1 ? '' : 's'}`,
            nzbs && `${nzbs} NZB${nzbs === 1 ? '' : 's'}`].filter(Boolean);
        r.addSummary.textContent = counts.length ? counts.join(' + ') + ' in this batch' : 'No items added yet';
        r.submitDownload.textContent = items.length ? `Add ${items.length} to queue` : 'Add to queue';
    }

    payload(items) {
        const r = this.refs;
        const data = new FormData();
        for (const source of ['torrent', 'usenet']) {
            const entries = items.filter(item => item.source === source);
            const links = entries.filter(item => item.url).map(item => item.url);
            if (links.length) data.set(source === 'torrent' ? 'urls' : 'nzbURLs', links.join('\n'));
            for (const {file} of entries) {
                if (file) data.append(source === 'torrent' ? 'files' : 'nzbFiles', file);
            }
        }
        data.set('arr', r.arr.value.trim());
        data.set('downloadFolder', r.downloadFolder.value);
        data.set('action', r.downloadAction.value);
        data.set('skipMultiSeason', r.skipMultiSeason.checked);
        if (items.some(item => item.source === 'torrent')) {
            data.set('downloadUncached', r.downloadUncached.checked);
            data.set('rmTrackerUrls', r.rmTrackerUrls.checked);
            if (!r.debrid.hidden && r.debrid.value) data.set('debrid', r.debrid.value);
        }
        return data;
    }

    result(message, warning, errors = []) {
        const panel = this.refs.addResult;
        panel.hidden = false;
        panel.classList.toggle('warn', warning);
        panel.textContent = message;
        for (const error of errors) {
            const line = document.createElement('p');
            line.textContent = error;
            panel.append(line);
        }
        if (!warning) {
            const link = document.createElement('a');
            link.href = window.urlBase;
            link.textContent = 'View queue';
            panel.append(' ', link);
        }
        panel.focus();
    }

    applyResults(items, results) {
        if (!Array.isArray(results) || results.length !== items.length || results.some(r => !r || typeof r.status !== 'string')) {
            throw new Error('Could not match results to this batch. Check the queue before retrying.');
        }
        const failed = items.filter((_, i) => results[i].status === 'error' || results[i].error);
        const errors = results.flatMap((result, i) => result.status === 'error' || result.error ?
            [`${items[i].file?.name || 'Item ' + (i + 1)} — ${result.error || 'Could not add this item'}`] : []);
        const links = source => failed.filter(f => f.source === source && f.url).map(f => f.url).join('\n');
        this.refs.magnetURI.value = links('torrent');
        this.refs.nzbURL.value = links('usenet');
        this.files = failed.filter(f => f.file);
        if (failed.length) this.source = failed[0].source;
        this.renderFiles();
        this.result(`Added ${items.length - failed.length} of ${items.length} to the queue.` +
            (failed.length ? ' Only failed items remain in the form.' : ''), !!failed.length, errors);
    }

    async handleSubmit(event) {
        event.preventDefault();
        if (this.busy) return;
        const r = this.refs;
        const items = this.items();
        const {limit, maxTotal} = r.downloadForm.dataset;
        if (!items.length) return this.result('Paste a link or choose a file first.', true);
        if (items.length > Number(limit)) return this.result(`Add up to ${limit} items per batch.`, true);
        if (this.files.reduce((sum, item) => sum + item.file.size, 0) >= Number(maxTotal)) {
            return this.result('This upload is too large. Split it into smaller batches.', true);
        }
        this.busy = r.addFields.disabled = true;
        r.addResult.hidden = true;
        r.submitDownload.textContent = 'Adding…';
        try {
            const response = await window.fetcher('/api/add', {method: 'POST', body: this.payload(items)});
            if (!response.ok) {
                const message = await response.text();
                return this.result(message.slice(0, 500) || `Request failed (HTTP ${response.status}).`, true);
            }
            this.applyResults(items, await response.json());
        } catch {
            this.result('Could not confirm the batch. Check the queue before retrying.', true);
        } finally {
            this.busy = r.addFields.disabled = false;
            this.render();
        }
    }
}

if (typeof module !== 'undefined') module.exports = DownloadManager;
