// The queue is paginated on the server. Only the visible page is selectable.
const queueStates = new Map([
    ['downloading', ['Downloading', 'arrow-down-circle', 'active']],
    ['pausedUP', ['Completed', 'check-circle', 'complete']],
    ['pausedDL', ['Paused', 'pause-circle', 'paused']],
    ['stalledDL', ['Stalled', 'hourglass-split', 'stalled']],
    ['error', ['Error', 'exclamation-circle', 'error']],
    ['queued', ['Queued', 'clock', 'paused']],
    ['paused', ['Paused', 'pause-circle', 'paused']]
]);

const fileChecks = new Map([
    ['broken', ['File check failed', 'error']],
    ['healthy', ['Last check passed', 'complete']],
    ['repairing', ['Checking files', 'active']],
    ['stale', ['Recheck needed', 'stalled']],
    ['unsupported', ['Check unavailable', 'paused']]
]);

class TorrentDashboard {
    constructor() {
        this.state = {
            torrents: [], fileChecks: {}, selectedEntries: new Set(), expanded: null,
            currentPage: 1, itemsPerPage: 20, totalPages: 0, total: 0
        };
        this.refs = Object.fromEntries(Array.from(document.querySelectorAll('.queue [id], #queueCount'),
            element => [element.id, element]));
        this.bindEvents();
        this.loadTorrents();
        setInterval(() => {
            if (!document.hidden && !this.request && !this.searchTimer) this.loadTorrents();
        }, 10000);
    }

    bindEvents() {
        const r = this.refs;
        r.refreshBtn.addEventListener('click', () => this.loadTorrents());
        r.searchInput.addEventListener('input', () => {
            clearTimeout(this.searchTimer);
            this.searchTimer = setTimeout(() => this.changePage(1), 300);
        });
        for (const option of r.stateFilter.options) {
            const button = document.createElement('button');
            button.type = 'button';
            button.value = option.value;
            button.textContent = option.text;
            button.addEventListener('click', () => {
                r.stateFilter.value = option.value;
                this.changePage(1);
            });
            r.stateTabs.append(button);
        }
        r.filterToggle.addEventListener('click', () => {
            r.filterToggle.setAttribute('aria-expanded', String(r.filterToggle.getAttribute('aria-expanded') !== 'true'));
        });
        for (const field of [r.categoryFilter, r.stateFilter, r.sortSelector]) {
            field.addEventListener('change', () => this.changePage(1));
        }
        r.clearFilters.addEventListener('click', () => {
            r.searchInput.value = r.categoryFilter.value = r.stateFilter.value = '';
            this.changePage(1);
            r.searchInput.focus();
        });
        r.paginationControls.addEventListener('click', event => {
            const button = event.target.closest('[data-page]');
            if (button && !button.disabled) this.changePage(Number(button.dataset.page));
        });
        r.selectAll.addEventListener('change', () => this.selectPage(r.selectAll.checked));
        r.clearSelection.addEventListener('click', () => this.selectPage(false));
        r.removeSelected.addEventListener('click', () => {
            this.reviewRemoval(this.state.torrents.filter(entry => this.state.selectedEntries.has(entry.info_hash)));
        });
        r.torrentsList.addEventListener('change', event => {
            if (!event.target.matches('[data-action="select"]')) return;
            const hash = event.target.closest('tr').dataset.hash;
            if (event.target.checked) this.state.selectedEntries.add(hash);
            else this.state.selectedEntries.delete(hash);
            this.updateSelection();
        });
        r.torrentsList.addEventListener('click', event => {
            const button = event.target.closest('button[data-action]');
            if (!button) return;
            const entry = this.findEntry(button);
            if (!entry) return;
            switch (button.dataset.action) {
                case 'title':
                case 'details':
                    this.showDetails(entry, button.dataset.action);
                    break;
                case 'copy-name':
                    this.copyText(entry.name, 'Name');
                    break;
                case 'copy-magnet':
                    this.copyText(`magnet:?xt=urn:btih:${entry.info_hash}`, 'Magnet link');
                    break;
                case 'remove':
                    this.reviewRemoval([entry]);
                    break;
            }
        });
        // The same controls are available by right-click, touch and keyboard.
        r.torrentsList.addEventListener('contextmenu', event => {
            if (!event.target.closest('.queue-row') || window.getSelection()?.toString()) return;
            const entry = this.findEntry(event.target);
            if (!entry) return;
            event.preventDefault();
            this.showDetails(entry, 'copy-name');
        });
        r.torrentsList.addEventListener('keydown', event => {
            if (event.key === 'Escape' && this.state.expanded) {
                const entry = this.findEntry(event.target);
                if (entry?.info_hash === this.state.expanded) this.showDetails(entry, 'title');
            }
        });
        r.removeProvider.addEventListener('change', () => this.updateRemovalText());
        r.cancelRemoval.addEventListener('click', () => r.removeDialog.close());
        r.confirmRemoval.addEventListener('click', () => this.confirmRemoval());
        r.removeDialog.addEventListener('close', () => { this.pendingRemoval = null; });
    }

    changePage(page) {
        this.state.currentPage = page;
        this.state.expanded = null;
        this.state.selectedEntries.clear();
        this.loadTorrents();
    }

    query() {
        const r = this.refs;
        const [sortBy, sortOrder] = r.sortSelector.value.split(':');
        const params = new URLSearchParams({
            page: this.state.currentPage, limit: this.state.itemsPerPage,
            sort_by: sortBy, sort_order: sortOrder, include_health: '1'
        });
        if (r.searchInput.value.trim()) params.set('search', r.searchInput.value.trim());
        if (r.categoryFilter.value) params.set('category', r.categoryFilter.value);
        if (r.stateFilter.value) params.set('state', r.stateFilter.value);
        return params;
    }

    async loadTorrents() {
        const r = this.refs;
        if (this.removing || r.removeDialog.open) return;
        clearTimeout(this.searchTimer);
        this.searchTimer = null;
        this.request?.abort();
        const request = new AbortController();
        this.request = request;
        const params = this.query();
        const key = params.toString();
        const changed = key !== this.lastQuery;
        this.updateFilters();
        r.queuePanel.setAttribute('aria-busy', 'true');
        r.refreshBtn.disabled = true;
        if (changed) {
            this.lastQuery = null;
            r.queueError.hidden = r.queueTable.hidden = r.selectionTools.hidden = r.queueCount.hidden = true;
            r.paginationInfo.textContent = r.lastUpdated.textContent = '';
            r.paginationControls.replaceChildren();
            this.emptyMessage('Loading queue…');
        }
        try {
            const response = await window.tessarrUtils.fetcher(`api/torrents?${key}`, {signal: request.signal});
            if (!response.ok) throw new Error('Queue unavailable');
            const data = await response.json();
            if (request.signal.aborted) return;
            const lastPage = Math.max(1, data.total_pages || 0);
            if (this.state.currentPage > lastPage) return this.changePage(lastPage);

            const entries = data.torrents || [];
            this.state.torrents = entries;
            this.state.fileChecks = data.file_checks || {};
            this.state.total = data.total || 0;
            this.state.totalPages = lastPage;
            this.reconcileSelection();
            this.updateCategories(data.categories || []);
            this.lastQuery = key;
            r.queueError.hidden = true;
            r.queueCount.hidden = false;
            r.queueCount.textContent = String(this.state.total);
            r.queueTable.hidden = entries.length === 0;
            r.emptyState.hidden = entries.length > 0;
            if (!entries.length) {
                const filtered = ['search', 'state', 'category'].some(name => params.has(name));
                this.emptyMessage(filtered ? 'No matching entries' : 'The queue is empty', filtered ? 'clear' : 'add');
            }
            this.renderTorrents();
            this.updateSelection();
            this.renderPagination();
            r.lastUpdated.textContent = `Updated ${new Date().toLocaleTimeString()}`;
        } catch (error) {
            if (request.signal.aborted) return;
            if (changed) this.emptyMessage('Queue unavailable');
            r.queueError.textContent = changed ? 'Could not load the queue. Try refreshing.' :
                'Refresh failed. Showing the last result. Refresh before removing entries.';
            r.queueError.hidden = false;
            this.updateSelection();
        } finally {
            if (this.request === request) {
                this.request = null;
                r.queuePanel.setAttribute('aria-busy', 'false');
                r.refreshBtn.disabled = false;
            }
        }
    }

    updateFilters() {
        const r = this.refs;
        for (const tab of r.stateTabs.children) {
            tab.setAttribute('aria-pressed', String(tab.value === r.stateFilter.value));
        }
        const count = [r.categoryFilter.value, r.stateFilter.value, r.sortSelector.selectedIndex].filter(Boolean).length;
        r.filterToggle.querySelector('span').textContent = count ? `Filters · ${count}` : 'Filters';
    }

    updateCategories(categories) {
        const select = this.refs.categoryFilter;
        const current = select.value;
        // A filter must remain removable after its last entry disappears.
        const choices = [...new Set([...categories, current])].filter(Boolean).sort();
        if (JSON.stringify(choices) === this.categoryKey) return;
        this.categoryKey = JSON.stringify(choices);
        select.replaceChildren(new Option('All categories', ''), ...choices.map(c => new Option(c, c)));
        select.value = current;
    }

    emptyMessage(message, action) {
        const r = this.refs;
        r.emptyState.hidden = false;
        r.emptyMessage.textContent = message;
        r.clearFilters.hidden = action !== 'clear';
        r.firstDownload.hidden = action !== 'add';
    }

    findEntry(element) {
        const hash = element.closest('tr[data-hash]')?.dataset.hash;
        return this.state.torrents.find(item => item.info_hash === hash);
    }

    selectPage(checked) {
        const ids = checked ? this.state.torrents.map(item => item.info_hash) : [];
        this.state.selectedEntries = new Set(ids);
        this.updateSelection();
    }

    reconcileSelection() {
        const visible = new Set(this.state.torrents.map(t => t.info_hash));
        for (const id of this.state.selectedEntries) {
            if (!visible.has(id)) this.state.selectedEntries.delete(id);
        }
        if (!visible.has(this.state.expanded)) this.state.expanded = null;
    }

    updateSelection() {
        const r = this.refs;
        const count = this.state.selectedEntries.size;
        r.selectionTools.hidden = count === 0 || r.queueTable.hidden;
        r.selectionCount.textContent = `${count} selected on this page`;
        r.selectAll.checked = count > 0 && count === this.state.torrents.length;
        r.selectAll.indeterminate = count > 0 && !r.selectAll.checked;
        for (const row of r.torrentsList.querySelectorAll('.queue-row')) {
            const selected = this.state.selectedEntries.has(row.dataset.hash);
            row.classList.toggle('is-selected', selected);
            row.querySelector('input').checked = selected;
        }
        r.removeSelected.disabled = !r.queueError.hidden;
        for (const button of r.torrentsList.querySelectorAll('[data-action="remove"]')) {
            button.disabled = !r.queueError.hidden;
        }
    }

    showDetails(entry, action) {
        const hash = entry.info_hash;
        this.state.expanded = this.state.expanded === hash && action !== 'copy-name' ? null : hash;
        this.renderTorrents(hash, action);
        this.updateSelection();
    }

    renderTorrents(hash, action) {
        const list = this.refs.torrentsList;
        // Preserve the focused control across polling, including a row that moved.
        if (!action && list.contains(document.activeElement)) {
            hash = document.activeElement.closest('tr')?.dataset.hash;
            action = document.activeElement.dataset.action;
        }
        const html = this.state.torrents.map((entry, i) => this.renderRow(entry, i)).join('');
        if (html !== this.previousRows) {
            list.innerHTML = html;
            this.previousRows = html;
            if (action) {
                const target = Array.from(list.querySelectorAll('[data-action]')).find(el =>
                    el.dataset.action === action && el.closest('tr').dataset.hash === hash);
                target?.focus({preventScroll: true});
            }
        }
    }

    renderRow(entry, index) {
        const name = this.escapeHtml(entry.name || 'Unnamed entry');
        const hash = this.escapeHtml(entry.info_hash);
        const expanded = this.state.expanded === entry.info_hash;
        const [label, icon, tone] = queueStates.get(entry.state) || [entry.state || 'Unknown', 'question-circle', 'paused'];
        const source = entry.active_provider || entry.debrid || '';
        const protocol = entry.protocol === 'nzb' ? 'NZB' : entry.protocol === 'torrent' ? 'Torrent' : entry.protocol;
        const check = this.state.fileChecks?.[entry.info_hash];
        const [checkLabel, checkTone] = fileChecks.get(check?.status) || [];
        const warning = checkLabel && checkTone !== 'complete'
            ? `<small class="queue-${checkTone}">${checkLabel}</small>` : '';
        const speed = entry.speed ?? entry.dlspeed;
        const raw = Number(entry.progress);
        const percent = Number.isFinite(raw) ? Math.round(Math.max(0, Math.min(1, raw)) * 100) : 0;
        const controls = expanded ? `aria-controls="queue-detail-${index}"` : '';
        return `<tr class="queue-row" data-hash="${hash}">
            <td><label class="queue-check">
                <input type="checkbox" data-action="select" aria-label="Select ${name}">
            </label></td>
            <td>
                <button type="button" data-action="title" class="queue-name" aria-expanded="${expanded}" ${controls}>${name}</button>
                <small>${entry.category ? this.escapeHtml(entry.category) + ' · ' : ''}${this.formatSize(entry.size)}</small>
            </td>
            <td class="queue-source">
                <i class="bi bi-${entry.protocol === 'nzb' ? 'newspaper' : 'magnet'}" aria-hidden="true"></i>
                <div><span>${this.escapeHtml(source || '—')}</span><small>${this.escapeHtml(protocol || 'Unknown')}</small></div>
            </td>
            <td class="queue-state">
                <span class="queue-${warning && tone === 'complete' ? 'paused' : tone}">
                    <i class="bi bi-${icon}" aria-hidden="true"></i>${this.escapeHtml(label)}
                </span>${warning}
            </td>
            <td class="queue-transfer">
                <div><span>${speed > 0 ? this.formatSize(speed) + '/s' : ''}</span>${percent}%</div>
                <progress class="queue-${tone}" value="${percent}" max="100" aria-label="${name} transfer"></progress>
            </td>
            <td><button class="queue-icon" type="button" data-action="details" aria-label="Details for ${name}"
                aria-expanded="${expanded}" ${controls}><i class="bi bi-chevron-${expanded ? 'down' : 'right'}" aria-hidden="true"></i>
            </button></td>
        </tr>${expanded ? this.renderDetails(entry, index, check) : ''}`;
    }

    renderDetails(entry, index, check) {
        const hash = this.escapeHtml(entry.info_hash);
        const torrent = entry.protocol === 'torrent';
        const pageURL = path => this.escapeHtml(window.tessarrUtils.joinURL(window.urlBase, path));
        const repairURL = check?.entry ? 'repair#' + new URLSearchParams({entry: check.entry}) : 'repair';
        const needsReview = check?.status === 'broken' || check?.status === 'stale';
        const needsLogs = entry.state === 'error' || entry.state === 'stalledDL';
        const field = (label, value) => `<div><dt>${label}</dt><dd>${this.escapeHtml(value)}</dd></div>`;
        const checkText = fileChecks.get(check?.status)?.[0] || 'No verified check';
        return `<tr class="queue-details" data-hash="${hash}" id="queue-detail-${index}"><td colspan="6">
            <dl>
                ${field('Added', this.formatDate(entry.added_on))}
                ${torrent ? field('Seeders', entry.seeders ?? entry.num_seeds ?? 'Unknown') : ''}
                ${entry.state === 'pausedUP' ? field('File health', checkText) : ''}
                ${check?.last_checked_at ? field('Last checked', this.formatDate(check.last_checked_at)) : ''}
                ${entry.last_progress_at ? field('Last progress', this.formatDate(entry.last_progress_at)) : ''}
                ${entry.error_count ? field('Errors', entry.error_count) : ''}
                ${entry.last_error_time ? field('Last error', this.formatDate(entry.last_error_time)) : ''}
                <div class="queue-id"><dt>${torrent ? 'Info hash' : 'ID'}</dt><dd>${hash}</dd></div>
            </dl>
            <div class="app-actions">
                ${needsReview ? `<a class="app-button app-primary" data-action="repair" href="${pageURL(repairURL)}">Review in Repair</a>` : ''}
                ${needsLogs ? `<a class="app-button" data-action="logs" href="${pageURL('debug/logs')}" target="_blank" rel="noopener noreferrer">View logs</a>` : ''}
                <button type="button" class="app-button" data-action="copy-name">Copy name</button>
                ${torrent ? '<button type="button" class="app-button" data-action="copy-magnet">Copy magnet</button>' : ''}
                <button type="button" class="app-button queue-danger" data-action="remove">Remove…</button>
            </div>
        </td></tr>`;
    }

    renderPagination() {
        const {currentPage, itemsPerPage, total, totalPages} = this.state;
        const start = (currentPage - 1) * itemsPerPage + 1;
        const end = Math.min(currentPage * itemsPerPage, total);
        const info = total ? `${start}–${end} of ${total}` : '';
        const r = this.refs;
        if (r.paginationInfo.textContent !== info) r.paginationInfo.textContent = info;
        const key = `${currentPage}/${totalPages}`;
        if (this.pagesKey === key && r.paginationControls.childElementCount) return;
        this.pagesKey = key;
        r.paginationControls.replaceChildren();
        if (totalPages <= 1) return;

        const button = (page, label, text, disabled) => {
            const el = document.createElement('button');
            el.type = 'button';
            el.textContent = text;
            el.dataset.page = page;
            el.setAttribute('aria-label', label);
            el.disabled = disabled;
            if (page === currentPage) el.setAttribute('aria-current', 'page');
            r.paginationControls.append(el);
        };
        button(currentPage - 1, 'Previous page', '‹', currentPage === 1);
        const pages = [1, currentPage - 1, currentPage, currentPage + 1, totalPages];
        let last = 0;
        for (const page of pages) {
            if (page <= last || page > totalPages) continue;
            if (page - last > 1) r.paginationControls.append('…');
            button(page, `Page ${page}`, page, page === currentPage);
            last = page;
        }
        button(currentPage + 1, 'Next page', '›', currentPage === totalPages);
    }

    async copyText(text, label) {
        try {
            await navigator.clipboard.writeText(text);
            window.tessarrUtils.createToast(`${label} copied`);
        } catch {
            window.tessarrUtils.createToast('Clipboard unavailable. Check browser permissions.', 'error');
        }
    }

    reviewRemoval(entries) {
        const r = this.refs;
        if (!entries.length || !r.queueError.hidden || this.removing || r.queueTable.hidden) return;
        // Freeze the reviewed set. A background refresh must never change its scope.
        this.request?.abort();
        this.pendingRemoval = entries;
        r.removeProvider.checked = false;
        r.removeTitle.textContent = entries.length === 1 ? 'Remove this entry?' : `Remove ${entries.length} entries?`;
        r.removeList.replaceChildren(...entries.map(entry => {
            const li = document.createElement('li');
            li.textContent = [entry.name, entry.active_provider || entry.debrid, entry.category].filter(Boolean).join(' · ');
            return li;
        }));
        this.updateRemovalText();
        r.removeDialog.showModal();
    }

    updateRemovalText() {
        const r = this.refs;
        const provider = r.removeProvider.checked;
        r.removeEffect.textContent = provider ?
            'Remove the queue entries, local outputs, linked library entries and associated provider copies. This may interrupt playback.' :
            'Remove the queue entries and their local outputs. Keep linked library entries and provider copies.';
        r.confirmRemoval.textContent = provider ? 'Remove from queue, library and providers' : 'Remove from queue';
    }

    async confirmRemoval() {
        const r = this.refs;
        const entries = this.pendingRemoval;
        if (!entries?.length || this.removing || !r.removeDialog.open) return;
        const provider = r.removeProvider.checked;
        this.removing = true;
        r.removeDialog.close();
        try {
            const url = this.removalURL(entries, provider);
            const response = await window.tessarrUtils.fetcher(url, {method: 'DELETE'});
            if (!response.ok || response.redirected) throw new Error('Removal failed');
            window.tessarrUtils.createToast(provider ? 'Queue and provider cleanup requested.' : 'Removed from queue.');
        } catch {
            window.tessarrUtils.createToast('Removal did not complete. Check the refreshed queue before retrying.', 'error');
        } finally {
            this.removing = false;
            this.state.selectedEntries.clear();
            await this.loadTorrents();
        }
    }

    removalURL(entries, removeFromDebrid) {
        const hashes = entries.map(entry => entry.info_hash);
        if (hashes.some(hash => !hash || hash.includes(','))) throw new Error('Invalid queue identifier');
        // Use the collection route for one or many items, including uncategorized entries.
        const params = new URLSearchParams({hashes: hashes.join(','), removeFromDebrid: String(removeFromDebrid)});
        return `api/torrents?${params}`;
    }

    formatSize(bytes) {
        if (!Number.isFinite(bytes) || bytes < 0) return '—';
        if (!bytes) return '0 B';
        const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB', 'PiB'];
        const i = Math.min(units.length - 1, Math.max(0, Math.floor(Math.log(bytes) / Math.log(1024))));
        return `${Number((bytes / 1024 ** i).toFixed(2))} ${units[i]}`;
    }

    formatDate(value) {
        if (!value || String(value).startsWith('0001-')) return 'Unknown';
        const date = new Date(value);
        return Number.isNaN(date.valueOf()) ? 'Unknown' : date.toLocaleString();
    }

    escapeHtml(value) {
        return String(value ?? '').replaceAll('&', '&amp;').replaceAll('<', '&lt;')
            .replaceAll('>', '&gt;').replaceAll('"', '&quot;').replaceAll("'", '&#39;');
    }
}

globalThis.TessarrTorrentDashboard = TorrentDashboard;
if (typeof document !== 'undefined') {
    document.addEventListener('DOMContentLoaded', () => {
        window.dashboard = new TorrentDashboard();
    });
}
