// Directory paths live in the URL. Selection and open details belong to one page.
const libraryGroups = new Map([
    ['__all__', 'All entries'], ['__bad__', 'Flagged entries'], ['nzbs', 'Usenet'], ['torrents', 'Torrents']
]);
const checkLabels = new Map([
    ['healthy', ['Last check passed', 'check-circle', 'good']],
    ['broken', ['Broken', 'exclamation-circle', 'bad']],
    ['repairing', ['Checking', 'hourglass-split', 'busy']],
    ['stale', ['Recheck needed', 'clock-history', 'warn']],
    ['unsupported', ['Unavailable', 'dash-circle', '']]
]);

function libraryNode(tag, className, text) {
    const node = document.createElement(tag);
    if (className) node.className = className;
    if (text) node.textContent = text;
    return node;
}

function libraryButton(label, action, className = 'app-button') {
    const button = libraryNode('button', className, label);
    button.type = 'button';
    button.addEventListener('click', action);
    return button;
}

function libraryIcon(name) {
    const icon = libraryNode('i', 'bi bi-' + name);
    icon.setAttribute('aria-hidden', 'true');
    return icon;
}

class FileBrowser {
    constructor() {
        this.refs = Object.fromEntries(Array.from(document.querySelectorAll('.library [id]'), node => [node.id, node]));
        this.selected = new Set();
        this.entries = [];
        this.checking = new Set();
        this.bindEvents();
        this.loadStateFromURL();
    }

    bindEvents() {
        const r = this.refs;
        r.refreshBtn.addEventListener('click', () => this.change({search: r.searchInput.value}, true));
        r.searchInput.addEventListener('input', () => {
            clearTimeout(this.debounce);
            clearTimeout(this.refreshTimer);
            this.debounce = setTimeout(() => this.change({search: r.searchInput.value, page: 1}, true), 250);
        });
        r.pageSizeSelect.addEventListener('change', () => this.change({limit: Number(r.pageSizeSelect.value), page: 1}));
        r.browseSort.addEventListener('change', () => this.change({sort_by: r.browseSort.value, page: 1}));
        r.sortDirection.addEventListener('click', () => this.change({sort_order: this.state.sort_order === 'asc' ? 'desc' : 'asc', page: 1}));
        r.prevPage.addEventListener('click', () => this.change({page: this.state.page - 1}));
        r.nextPage.addEventListener('click', () => this.change({page: this.state.page + 1}));
        r.selectAllCheckbox.addEventListener('change', () => this.selectAll(r.selectAllCheckbox.checked));
        r.clearSelectionBtn.addEventListener('click', () => this.selectAll(false));
        r.bulkDownloadBtn.addEventListener('click', () => {
            for (const entry of this.selected) this.downloadLink(entry).click();
        });
        r.bulkDeleteBtn.addEventListener('click', () => this.reviewRemoval([...this.selected]));
        r.cancelBrowseRemoval.addEventListener('click', () => r.browseRemoval.close());
        r.confirmBrowseRemoval.addEventListener('click', () => this.remove());
        window.addEventListener('popstate', () => this.loadStateFromURL());
    }

    loadStateFromURL() {
        const params = new URLSearchParams(location.search);
        const sort = params.get('sort_by');
        const limit = Number(params.get('limit'));
        const page = Number(params.get('page'));
        this.state = {
            path: params.get('path') || '/__all__',
            page: Number.isSafeInteger(page) && page > 0 ? page : 1,
            limit: [20, 50, 100].includes(limit) ? limit : 20,
            sort_by: ['name', 'size', 'mod_time', 'active_debrid'].includes(sort) ? sort : 'name',
            sort_order: params.get('sort_order') === 'desc' ? 'desc' : 'asc',
            search: params.get('search') || ''
        };
        this.load();
    }

    change(values, replace = false) {
        Object.assign(this.state, values);
        const url = new URL(location.href);
        url.search = new URLSearchParams(this.state);
        history[replace ? 'replaceState' : 'pushState']({}, '', url);
        this.load();
    }

    directory(path, text, className) {
        const a = libraryNode('a', className, text);
        a.href = window.urlBase + 'browse?' + new URLSearchParams({path});
        a.addEventListener('click', e => {
            if (e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
            e.preventDefault();
            this.change({path, search: '', page: 1});
        });
        return a;
    }

    toolbar() {
        const r = this.refs;
        const state = this.state;
        r.pageSizeSelect.value = state.limit;
        r.searchInput.value = state.search;
        r.browseSort.value = state.sort_by;
        const ascending = state.sort_order === 'asc';
        r.sortDirection.setAttribute('aria-label', ascending ? 'Sort descending' : 'Sort ascending');
        r.sortDirection.title = r.sortDirection.getAttribute('aria-label');
        r.sortDirection.replaceChildren(libraryIcon(ascending ? 'sort-up' : 'sort-down'));
        r.breadcrumbNav.replaceChildren(this.directory('/', 'Library'));
        this.parts = state.path.split('/').filter(Boolean);
        this.parts.forEach((part, i) => {
            const path = '/' + this.parts.slice(0, i + 1).join('/');
            r.breadcrumbNav.append(libraryIcon('chevron-right'), this.directory(path, i ? part : libraryGroups.get(part) || part));
        });
        r.breadcrumbNav.lastChild.setAttribute('aria-current', 'page');
    }

    async load() {
        clearTimeout(this.debounce);
        clearTimeout(this.refreshTimer);
        this.controller?.abort();
        const {signal} = this.controller = new AbortController();
        const r = this.refs;
        this.toolbar();
        this.entries = [];
        this.selected.clear();
        this.updateSelection();
        r.browseRemoval.close();
        r.fileBrowserList.replaceChildren();
        r.paginationInfo.textContent = r.pageNumber.textContent = '';
        r.prevPage.disabled = r.nextPage.disabled = true;
        r.emptyState.hidden = false;
        r.emptyState.textContent = 'Loading folder…';
        try {
            if (this.parts.length > 3 || this.parts.some(p => p === '.' || p === '..')) throw new Error('Invalid library path');
            const {path, ...params} = this.state;
            const endpoint = window.urlBase + 'api/browse/' + this.parts.map(encodeURIComponent).join('/');
            const response = await fetch(endpoint + '?' + new URLSearchParams({...params, include_health: 1}), {signal});
            if (!response.ok) throw new Error('Could not open this folder.');
            const data = await response.json();
            if (signal.aborted) return;
            const last = Math.max(1, data.total_pages);
            if (params.page > last) return this.change({page: last}, true);
            this.entries = data.entries || [];
            this.render(data.total, last);
            if (this.entries.some(e => e.check?.status === 'repairing')) {
                this.refreshTimer = setTimeout(() => {
                    if (!this.selected.size && !r.browseRemoval.open && !r.fileBrowserList.contains(document.activeElement)
                        && r.searchInput.value === this.state.search && !document.hidden && !this.removing) this.load();
                }, 4000);
            }
        } catch (err) {
            if (signal.aborted) return;
            r.emptyState.replaceChildren('Could not open this folder. ', libraryButton('Try again', () => this.load(), 'work-link'),
                ' · ', this.directory('/', 'Back to library', 'work-link'));
        }
    }

    render(total, last) {
        const r = this.refs;
        const {page, limit, search} = this.state;
        r.emptyState.hidden = this.entries.length > 0;
        if (!this.entries.length) {
            if (search) r.emptyState.replaceChildren('No matching items. ', libraryButton('Clear search', () => this.change({page: 1, search: ''}), 'work-link'));
            else r.emptyState.textContent = 'This folder is empty.';
        }
        r.fileBrowserList.replaceChildren(...this.entries.map((entry, i) => this.row(entry, i)));
        const start = (page - 1) * limit;
        r.paginationInfo.textContent = total ? `${start + 1}–${start + this.entries.length} of ${total}` : '0 items';
        r.pageNumber.textContent = `${page} / ${last}`;
        r.prevPage.disabled = page <= 1;
        r.nextPage.disabled = page >= last;
        this.updateSelection();
    }

    downloadLink(entry) {
        const link = libraryNode('a', 'app-button', 'Download');
        const folder = this.parts.at(-1);
        link.href = window.urlBase + 'api/browse/download/' + encodeURIComponent(folder) + '/' + encodeURIComponent(entry.name);
        link.download = entry.name;
        return link;
    }

    row(entry, index) {
        const root = !this.parts.length;
        const name = root ? libraryGroups.get(entry.name) || entry.name : entry.name;
        const item = libraryNode('article');
        const line = libraryNode('div', 'work-row browse-row');
        const group = libraryNode('div', 'browse-name');
        const text = libraryNode('div');
        if (!root && (entry.can_delete || !entry.is_dir)) {
            const select = libraryNode('input');
            select.type = 'checkbox';
            select.setAttribute('aria-label', 'Select ' + name);
            select.addEventListener('change', () => {
                if (select.checked) this.selected.add(entry);
                else this.selected.delete(entry);
                this.updateSelection();
            });
            group.append(select);
        }
        group.append(libraryIcon(entry.is_dir ? 'folder2' : 'file-earmark'), text);
        const title = entry.is_dir ? this.directory(entry.path, name) : libraryNode('span', '', name);
        const source = entry.protocol === 'nzb' ? 'Usenet' : entry.active_debrid || (entry.protocol === 'torrent' ? 'Torrent' : '');
        const info = root ? entry.name : [this.size(entry.size), source, entry.mod_time].filter(Boolean).join(' · ');
        text.append(title, libraryNode('p', 'work-muted', info));
        line.append(group);
        item.append(line);
        if (root) {
            if (entry.is_dir) line.append(this.directory(entry.path, 'Open', 'work-link'));
            return item;
        }
        const parent = entry.is_dir ? entry.name : this.parts.at(-1);
        const check = entry.check;
        const status = this.checking.has(parent) ? 'repairing' : check?.status;
        const [label, icon, tone] = checkLabels.get(status) || ['Not checked', 'question-circle', ''];
        const badge = libraryNode('span', 'work-tag');
        badge.dataset.tone = tone;
        const fileLabel = check?.failed_file ? 'File failed' : status === 'broken' ? 'Entry broken' :
            status === 'healthy' ? 'Entry passed' : label;
        badge.append(libraryIcon(icon), document.createTextNode(entry.is_dir ? label : fileLabel));
        const details = libraryNode('div', 'work-details work-stack');
        details.id = 'library-details-' + index;
        details.hidden = entry.path !== this.expanded;
        const toggle = libraryButton('Details', () => {
            if (!details.hidden) {
                details.hidden = true;
                this.expanded = null;
            } else {
                for (const other of this.refs.fileBrowserList.querySelectorAll('[aria-expanded=true]')) {
                    other.setAttribute('aria-expanded', 'false');
                    document.getElementById(other.getAttribute('aria-controls')).hidden = true;
                }
                details.hidden = false;
                this.expanded = entry.path;
            }
            toggle.setAttribute('aria-expanded', String(!details.hidden));
        }, 'work-link');
        toggle.setAttribute('aria-controls', details.id);
        toggle.setAttribute('aria-expanded', String(!details.hidden));
        toggle.setAttribute('aria-label', 'Details for ' + name);
        item.addEventListener('contextmenu', event => {
            if (event.target.closest('a, button, input')) return;
            event.preventDefault();
            if (details.hidden) toggle.click();
            toggle.focus();
        });
        const actions = libraryNode('div', 'app-actions');
        if (!entry.is_dir) actions.append(this.downloadLink(entry));
        actions.append(toggle);
        line.append(badge, actions);
        const summary = {
            broken: `${check?.broken || 0} of ${check?.files || 0} files failed the last entry check.`,
            stale: 'The stored result is out of date. Recheck this entry.',
            repairing: 'The entry check is in progress.',
            unsupported: 'This entry does not support read checks.',
            healthy: 'The last entry check passed.'
        }[status] || 'No verified check for this entry.';
        const time = new Date(check?.last_checked_at);
        details.append(libraryNode('p', '', summary + (time.getFullYear() > 1 ? ' Checked ' + time.toLocaleString() + '.' : '')));
        if (!entry.is_dir) details.append(libraryNode('p', 'work-muted', 'Entry · ' + parent));
        const tools = libraryNode('div', 'app-actions');
        const button = libraryButton('Recheck entry', () => this.recheck(parent, button));
        button.disabled = status === 'repairing';
        tools.append(button);
        if (status === 'broken' || status === 'stale') {
            const review = libraryNode('a', 'app-button app-primary', 'Review in Repair');
            review.href = window.urlBase + 'repair#' + new URLSearchParams({entry: check.entry || parent});
            tools.append(review);
        }
        if (entry.can_delete) tools.append(libraryButton('Delete entry', () => this.reviewRemoval([entry]), 'app-button work-danger'));
        details.append(tools);
        item.append(details);
        return item;
    }

    size(bytes) {
        if (!Number.isFinite(bytes) || bytes <= 0) return '0 B';
        const i = Math.min(5, Math.floor(Math.log(bytes) / Math.log(1024)));
        return (bytes / 1024 ** i).toFixed(i ? 1 : 0) + ' ' + ['B', 'KiB', 'MiB', 'GiB', 'TiB', 'PiB'][i];
    }

    selectAll(checked) {
        for (const input of this.refs.fileBrowserList.querySelectorAll('input[type=checkbox]')) {
            if (input.checked !== checked) input.click();
        }
    }

    updateSelection() {
        const r = this.refs;
        const eligible = this.parts.length ? this.entries.filter(e => e.can_delete || !e.is_dir) : [];
        const n = this.selected.size;
        r.selectAllCheckbox.disabled = !eligible.length;
        r.selectAllCheckbox.checked = !!n && n === eligible.length;
        r.selectAllCheckbox.indeterminate = !!n && n < eligible.length;
        r.selectAllCheckbox.parentElement.hidden = !eligible.length;
        r.selectionLabel.textContent = n ? `${n} selected` : 'Select page';
        r.bulkActionsBar.hidden = !n;
        r.browseScope.hidden = !!n;
        r.browseScope.textContent = !this.parts.length ? 'Library folders' :
            this.parts.length === 1 ? 'Entry health' : 'Checks apply to the whole entry unless a file failed';
        r.bulkDownloadBtn.hidden = !n || [...this.selected].some(e => e.is_dir);
        r.bulkDeleteBtn.hidden = !n || [...this.selected].some(e => !e.can_delete);
    }

    async recheck(name, button) {
        if (this.checking.has(name)) return;
        this.checking.add(name);
        button.disabled = true;
        try {
            const url = window.urlBase + 'api/repair/health/' + encodeURIComponent(name) + '/check';
            const res = await fetch(url, {method: 'POST'});
            if (!res.ok) throw new Error();
            window.createToast('Entry check started. Refresh to see the latest result.', 'info');
            if (button.isConnected && !this.selected.size && !this.refs.browseRemoval.open) this.load();
        } catch {
            window.createToast('Could not start the entry check. Review Repair for details.', 'error');
        } finally {
            this.checking.delete(name);
            button.disabled = false;
        }
    }

    reviewRemoval(entries) {
        if (this.removing || !entries.length || entries.some(e => !e.can_delete || !e.info_hash || !this.entries.includes(e))) return;
        this.targets = entries;
        this.refs.browseTargets.replaceChildren(...entries.map(e => libraryNode('li', '', e.name)));
        this.refs.browseRemoval.showModal();
    }

    async remove() {
        const dialog = this.refs.browseRemoval;
        if (this.removing || !dialog.open || !this.targets?.length) return;
        const ids = this.targets.map(e => e.info_hash);
        this.removing = true;
        dialog.close();
        try {
            const response = await fetch(window.urlBase + 'api/browse/torrents/batch', {
                method: 'DELETE', headers: {'Content-Type': 'application/json'}, body: JSON.stringify({ids})
            });
            if (!response.ok || !(await response.json()).success) throw new Error();
            window.createToast('Library entries deleted.');
        } catch {
            window.createToast('Deletion was not confirmed for every entry. Review the refreshed list.', 'error');
        } finally {
            this.removing = false;
            this.load();
        }
    }
}

if (typeof module !== 'undefined') module.exports = FileBrowser;
