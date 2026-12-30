const repairElement = id => document.getElementById(id);
const healthNames = {broken: 'Broken', repairing: 'Checking', stale: 'Recheck needed', healthy: 'Healthy', unknown: 'Unknown', unsupported: 'Unsupported'};
const checkNames = {...healthNames, incomplete: 'Incomplete'};

const incompleteCauses = new Map([
    ['check_timeout', 'The entry check ran out of time.'],
    ['check_cancelled', 'The entry check was cancelled.'],
    ['probe_timeout', 'The file check timed out.'],
    ['probe_cancelled', 'The file check was cancelled.'],
    ['failed_range_evidence_unavailable', 'The failed playback range was not recorded. A general file check cannot verify that read.'],
    ['failed_range_evidence_incomplete', 'Only some failed playback ranges were recorded. A general file check cannot verify the missing ranges.'],
    ['failed_range_identity_changed', 'The saved playback range no longer matches the file.'],
    ['failed_range_check_incomplete', 'Tessarr could not verify all the bytes in the failed playback range.'],
    ['probe_target_changed', 'The file or its source changed during the check.'],
    ['probe_target_unavailable', 'Tessarr could not verify the current source.'],
    ['progress_persistence_failed', 'Tessarr could not save the file check.'],
    ['protocol_skipped', 'The file was outside the selected protocol.'],
    ['missing_infohash', 'The file has no source identifier.'],
    ['entry_not_found', 'Tessarr could not load the source entry.'],
    ['placement_not_found', 'The active provider has no matching entry.'],
    ['placement_file_not_found', 'The active provider has no matching file.'],
    ['usenet_client_not_configured', 'No Usenet client is configured.'],
    ['provider_check_unsupported', 'The provider does not support this check.'],
    ['provider_probe_error', 'The provider returned no conclusive result.'],
    ['usenet_probe_error', 'The Usenet check returned no conclusive result.'],
    ['unrestrict_link_error', 'Tessarr could not verify the download link.'],
    ['no_active_files', 'There were no active files to check.']
]);

function incompleteDetails(detail, h) {
    const groups = new Map();
    for (const name of h.incomplete_files || []) {
        const reason = Object.hasOwn(h.incomplete_reasons || {}, name) ? h.incomplete_reasons[name] : h.incomplete_reason;
        if (!groups.has(reason)) groups.set(reason, []);
        groups.get(reason).push(name);
    }
    if (h.incomplete_reason && !groups.has(h.incomplete_reason)) groups.set(h.incomplete_reason, []);
    for (const [reason, names] of groups) {
        const explanation = incompleteCauses.get(reason) || 'The check did not finish. Recheck this entry for details.';
        if (!names.length) {
            detail.append(repairNode('p', '', explanation));
            continue;
        }
        const group = repairNode('details', 'issue-file');
        group.append(repairNode('summary', '', explanation + ' · ' + names.length + (names.length === 1 ? ' file' : ' files')));
        group.append(repairNode('p', 'work-muted', names.join(' · ')));
        detail.append(group);
    }
}

function repairNode(tag, className, text) {
    const element = document.createElement(tag);
    if (className) element.className = className;
    if (text) element.textContent = text;
    return element;
}

function repairAction(text, handler, style = 'app-button') {
    const button = repairNode('button', style, text);
    button.type = 'button';
    button.addEventListener('click', handler);
    return button;
}

function repairTime(value) {
    const date = new Date(value);
    return value && date.getFullYear() > 1 ? date.toLocaleString() : '';
}

class RepairManager {
    constructor() {
        this.api = window.urlBase + 'api';
        this.latestStatus = {};
        this.page = 1;
        this.pageSize = 25;
        this.entries = [];
        this.pending = new Set();
        this.listRevision = this.statusRevision = this.historyRevision = 0;
        this.bind();
        this.showPanel();
        this.updateControls();
        this.loadStatus();
        this.loadConfig();
    }

    bind() {
        const $ = repairElement;
        for (const button of document.querySelectorAll('.repair [data-dismiss]')) {
            button.addEventListener('click', () => button.closest('dialog').close());
        }
        window.addEventListener('hashchange', () => this.showPanel());
        $('refreshBrokenBtn').addEventListener('click', () => { this.loadBroken(); this.loadStatus(); });
        $('previousBroken').addEventListener('click', () => this.showPage(this.page - 1));
        $('nextBroken').addEventListener('click', () => this.showPage(this.page + 1));
        $('fixBrokenBtn').addEventListener('click', () => this.reviewReplacement(this.eligibleEntries()));
        $('confirmReplace').addEventListener('click', () => this.replaceEntries());
        $('runNowBtn').addEventListener('click', () => this.openRunModal());
        $('checkScope').addEventListener('change', () => this.updateScope());
        $('runProtocol').addEventListener('change', () => this.updateScope());
        $('runAutoRepair').addEventListener('change', () => this.updateScope());
        $('runRepairForm').addEventListener('submit', e => { e.preventDefault(); this.runNow(); });
        $('stopRunBtn').addEventListener('click', () => this.stopRun());
        $('refreshCleanupBtn').addEventListener('click', () => this.loadCleanup());
        $('clearStateBtn').addEventListener('click', () => this.openClearStateModal());
        $('clearStateForm').addEventListener('submit', e => { e.preventDefault(); this.clearState(); });
        $('refreshHistoryBtn').addEventListener('click', () => this.loadHistory());
        $('clearHistoryBtn').addEventListener('click', () => this.clearHistory());
    }

    showPanel() {
        const hash = window.location.hash.slice(1);
        this.section = ['history', 'par2', 'cleanup'].includes(hash) ? hash : 'attention';
        this.target = new URLSearchParams(hash).get('entry');
        const $ = repairElement;
        $('repairFeedback').hidden = true;
        for (const link of $('repairTools').querySelectorAll('a')) {
            const current = link.hash === '#' + this.section;
            if (current) link.setAttribute('aria-current', 'location');
            else link.removeAttribute('aria-current');
            $(link.getAttribute('aria-controls')).hidden = !current;
        }
        clearInterval(this.cleanupTimer);
        if (this.par2Recovery) {
            this.par2Recovery.stopped = this.section !== 'par2';
            clearTimeout(this.par2Recovery.timer);
        }
        if (this.section === 'attention') {
            this.page = 1;
            this.expanded = undefined;
            this.loadBroken();
        } else if (this.section === 'history') {
            this.loadHistory();
        } else if (this.section === 'par2') {
            if (this.par2Recovery) this.par2Recovery.loadJobs();
            else this.par2Recovery = new PAR2RecoveryManager(this.api);
            if (this.recoveryQuery) {
                $('par2Search').value = this.recoveryQuery;
                this.recoveryQuery = '';
                this.par2Recovery.resetTargets();
                this.par2Recovery.search(true);
            }
        } else {
            this.loadCleanup();
            this.cleanupTimer = setInterval(() => {
                if (!document.hidden && !$('cleanupWorkList').contains(document.activeElement)) this.loadCleanup();
            }, 15000);
        }
    }

    async loadConfig() {
        try {
            this.config = await this.fetchJSON(this.api + '/repair/config');
            this.schedule();
        } catch { this.config = null; this.schedule(); }
    }

    schedule() {
        const status = this.latestStatus;
        if (this.statusFailed || status.enabled === undefined) return;
        const next = repairTime(status.next_run_at);
        const schedule = !status.enabled ? 'Scheduled checks off' : next ? 'Next check ' + next : 'Scheduled checks on';
        const auto = this.config ? 'Automatic repair ' + (this.config.auto_repair ? 'on' : 'off') : 'Automatic repair setting unavailable';
        repairElement('repairStatusLine').textContent = schedule + ' · ' + auto;
    }

    async loadStatus() {
        clearTimeout(this.statusTimer);
        const revision = ++this.statusRevision;
        try {
            const status = await this.fetchJSON(this.api + '/repair/status');
            if (revision !== this.statusRevision) return;
            const last = this.latestStatus;
            const finished = last.active_run && last.active_run.id !== status.active_run?.id;
            const changed = last.health_counts && ['broken', 'unknown'].some(key => last.health_counts[key] !== status.health_counts?.[key]);
            // Background checks can update incomplete reasons without changing health totals.
            const eventsChanged = last.event_queue && status.event_queue &&
                last.event_queue.processed !== status.event_queue.processed;
            this.latestStatus = status;
            this.statusFailed = false;
            this.renderStatus(status);
            if (this.section === 'attention' && (finished || changed || eventsChanged)) this.loadBroken();
            if (this.section === 'history' && finished) this.loadHistory();
        } catch {
            if (revision !== this.statusRevision) return;
            this.statusFailed = true;
            repairElement('repairStatusLine').textContent = 'Run status unavailable. Retrying…';
            this.updateControls();
        } finally {
            if (revision === this.statusRevision) {
                this.statusTimer = setTimeout(() => this.loadStatus(), this.latestStatus.active_run ? 2000 : 15000);
            }
        }
    }

    updateControls() {
        const $ = repairElement;
        const busy = !!this.latestStatus.active_run || this.statusFailed || this.latestStatus.enabled === undefined;
        for (const button of document.querySelectorAll('[data-needs-idle], #runNowBtn, #fixBrokenBtn, #clearStateBtn')) {
            button.disabled = busy || !!this.pending.size;
        }
        $('confirmReplace').disabled = busy || this.replacing || !!this.pending.size;
        $('runRepairSubmitBtn').disabled = busy || this.starting || !!this.pending.size;
    }

    renderStatus(status) {
        const $ = repairElement;
        this.schedule();
        this.updateControls();
        const run = status.active_run;
        $('activeRunPanel').hidden = !run;
        $('stopRunBtn').disabled = !run;
        if (run) {
            $('activeRunStage').textContent = 'Active run · ' + (run.stage || 'running');
            $('activeRunStarted').textContent = [repairTime(run.started_at), run.id].filter(Boolean).join(' · ');
            this.renderRunStats($('activeRunStats'), run.stats || {});
        }
        const counts = status.health_counts || {};
        if (this.section !== 'attention') this.count(counts.broken || 0);
        $('healthCountsGrid').replaceChildren(...Object.entries(healthNames).map(([key, label]) =>
            repairNode('span', '', `${label} · ${counts[key] || 0}`)));
    }

    count(total) {
        const badge = repairElement('brokenCountBadge');
        badge.textContent = total;
        badge.hidden = !total;
    }

    async loadBroken() {
        const $ = repairElement;
        const revision = ++this.listRevision;
        const target = this.target;
        try {
            const rows = await this.fetchJSON(this.api + '/repair/health?status=broken&include_incomplete=true');
            if (revision !== this.listRevision || this.section !== 'attention') return;
            if (!Array.isArray(rows)) throw new Error('Invalid check data');
            const entries = rows.filter(h => h.entry_name && !h.cleared && !h.archived &&
                (h.status === 'broken' || this.checkStatus(h, false) === 'incomplete'));
            entries.sort((a, b) => Number(b.status === 'broken') - Number(a.status === 'broken') ||
                Date.parse(b.last_checked_at) - Date.parse(a.last_checked_at) ||
                a.entry_name.localeCompare(b.entry_name));
            const total = entries.length;
            const broken = entries.filter(h => h.status === 'broken').length;
            let notice = '';
            if (target) {
                const index = entries.findIndex(h => h.entry_name === target);
                if (index >= 0) entries.unshift(...entries.splice(index, 1));
                else {
                    // A linked check may have changed since Browse or Queue rendered.
                    const h = await this.fetchJSON(this.api + '/repair/health/' + encodeURIComponent(target)).catch(() => null);
                    if (revision !== this.listRevision || this.section !== 'attention') return;
                    if (h && h.entry_name === target && !h.archived && !h.cleared) {
                        entries.unshift(h);
                        notice = 'Showing the linked entry first.';
                    } else notice = 'The linked check is no longer available.';
                }
            }
            $('issueTitle').textContent = entries.length > total ? 'Entry checks' : 'Broken and incomplete checks';
            $('attentionNotice').hidden = !notice;
            $('attentionNotice').textContent = notice;
            this.entries = entries;
            this.count(broken);
            this.showPage(this.page, true);
        } catch {
            if (revision !== this.listRevision) return;
            this.entries = [];
            $('brokenFooter').hidden = $('attentionNotice').hidden = true;
            $('brokenList').replaceChildren(repairNode('p', 'work-empty', 'Could not load checks. Refresh to try again.'));
            this.count(0);
        }
    }

    showPage(page, refresh = false) {
        const $ = repairElement;
        const n = this.entries.length;
        const pages = Math.max(1, Math.ceil(n / this.pageSize));
        this.page = Math.max(1, Math.min(page, pages));
        const start = (this.page - 1) * this.pageSize;
        const rows = this.entries.slice(start, start + this.pageSize);
        const list = $('brokenList');
        const focus = list.contains(document.activeElement) ? document.activeElement.id : '';
        if (!refresh || this.expanded === undefined || (this.expanded && !rows.some(h => h.entry_name === this.expanded))) {
            this.expanded = rows[0]?.entry_name;
        }
        list.replaceChildren(...rows.map((h, i) => this.issue(h, i)));
        if (!n) list.append(repairNode('p', 'work-empty', this.pending.size ?
            'Rechecking entries…' : 'No broken or incomplete checks. Run checks to update library health.'));
        $('brokenFooter').hidden = !n;
        $('brokenPaginationInfo').textContent = `${start + 1}–${start + rows.length} of ${n}`;
        $('brokenPaginationControls').hidden = pages <= 1;
        $('previousBroken').disabled = this.page <= 1;
        $('nextBroken').disabled = this.page >= pages;
        const eligible = this.eligibleEntries().length;
        $('fixBrokenBtn').hidden = eligible < 2;
        $('fixBrokenBtn').textContent = `Review all ${eligible} replacements`;
        this.updateControls();
        if (focus) $(focus)?.focus({preventScroll: true});
    }

    // Only a versioned, linked file can be confirmed for replacement.
    replaceable(h) {
        return !!h.replacement_revision && !!h.entry_name && h.entry_name.trim() === h.entry_name && !h.dirty && !h.cleared && !h.archived &&
            h.status === 'broken' && !this.pending.has(h.entry_name) &&
            h.broken_files?.some(file => file.arr_name && file.arr_file_id > 0);
    }

    eligibleEntries() {
        return this.entries.filter(h => this.replaceable(h));
    }

    checkStatus(h, includePending = true) {
        if ((includePending && this.pending.has(h.entry_name)) || h.status === 'repairing') return 'repairing';
        if (h.dirty && (h.incomplete_reason || h.incomplete_files?.length)) return 'incomplete';
        if (h.dirty) return 'stale';
        const overdue = repairTime(h.next_check_due_at) && Date.parse(h.next_check_due_at) <= Date.now();
        if (h.status === 'healthy' && (!repairTime(h.last_checked_at) || overdue)) return 'stale';
        return h.status;
    }

    issue(h, index) {
        const name = h.entry_name;
        const status = this.checkStatus(h);
        const item = repairNode('article');
        const toggle = repairNode('button', 'work-row issue-header');
        toggle.type = 'button';
        toggle.id = 'issue-' + index;
        toggle.setAttribute('aria-expanded', String(this.expanded === name));
        toggle.setAttribute('aria-controls', toggle.id + '-details');
        const copy = repairNode('span', 'issue-name', name);
        const protocol = h.protocol === 'nzb' ? 'Usenet' : h.protocol === 'torrent' ? 'Torrent' : '';
        const count = h.broken_count || h.broken_files?.length;
        const summary = count && (status === 'broken' || status === 'incomplete') ? `${count} of ${h.file_count || count} files failed` : '';
        const when = repairTime(h.last_checked_at);
        copy.append(repairNode('span', 'work-muted', [protocol, summary, when && 'Checked ' + when].filter(Boolean).join(' · ')));
        const badge = repairNode('span', 'work-tag', checkNames[status] || 'Unknown');
        badge.dataset.tone = ({broken:'bad', repairing:'busy', stale:'warn', incomplete:'warn', healthy:'good'})[status] || '';
        const caret = repairNode('i', 'bi bi-chevron-down');
        caret.setAttribute('aria-hidden','true');
        toggle.append(copy, badge, caret);
        const detail = repairNode('div', 'work-details work-stack');
        detail.id = toggle.id + '-details';
        detail.hidden = this.expanded !== name;
        const expand = () => {
            this.expanded = detail.hidden ? name : null;
            for (const other of repairElement('brokenList').querySelectorAll('.issue-header')) {
                const open = other === toggle && this.expanded === name;
                other.setAttribute('aria-expanded', String(open));
                other.nextElementSibling.hidden = !open;
            }
            if (!detail.hidden && !detail.childElementCount) this.issueDetails(detail, h, status);
            this.updateControls();
        };
        toggle.addEventListener('click', expand);
        if (!detail.hidden) this.issueDetails(detail, h, status);
        item.append(toggle, detail);
        return item;
    }

    issueDetails(detail, h, status) {
        const files = h.broken_files || [];
        const canReplace = this.replaceable(h);
        let guidance = 'Recheck this entry to update its file health.';
        if (status === 'broken') guidance = canReplace ?
            'Recheck before requesting a replacement. A recheck alone leaves files in place.' :
            'No linked Arr file is available for replacement. Run a check by media ID to look up the Arr files.';
        if (status === 'stale') guidance = 'This check is out of date. Recheck the entry before acting on earlier results.';
        if (status === 'incomplete') guidance = files.length ?
            'Some files failed. Replacement is unavailable until the check finishes.' :
            'No failures confirmed yet. The entry still needs verification.';
        if (status === 'repairing') guidance = 'A check is in progress. Previous results may change.';
        if (status === 'healthy') guidance = 'The latest entry check passed.';
        detail.append(repairNode('p', '', guidance));
        if (status === 'incomplete') {
            incompleteDetails(detail, h);
        } else if (h.failure_reason || h.dirty_reason) {
            detail.append(repairNode('p', 'work-muted', h.dirty_reason || h.failure_reason));
        }
        for (const file of files) {
            const row = repairNode('div', 'issue-file');
            row.append(repairNode('strong', '', file.file_name || 'Unnamed file'));
            const facts = [file.size && this.formatBytes(file.size), file.arr_name,
                file.media_id && 'Media ID ' + file.media_id, file.episode_id && 'Episode ID ' + file.episode_id,
                file.arr_file_id && 'File ID ' + file.arr_file_id].filter(Boolean);
            if (facts.length) row.append(repairNode('p', 'work-muted', facts.join(' · ')));
            if (file.reason && (status === 'incomplete' || file.reason !== h.failure_reason)) row.append(repairNode('p', '', file.reason));
            detail.append(row);
        }
        const actions = repairNode('div', 'app-actions');
        const check = repairAction('Recheck entry', () => this.recheckOne(h), 'app-button app-primary');
        check.id = detail.id + '-check';
        check.dataset.needsIdle = '';
        if (status !== 'repairing') actions.append(check);
        if (canReplace) {
            const review = repairAction('Review replacement', () => this.reviewReplacement([h]));
            review.dataset.needsIdle = '';
            actions.append(review);
        } else if (status === 'broken') {
            const media = repairAction('Check by media ID', () => this.openRunModal('media'));
            media.dataset.needsIdle = '';
            actions.append(media);
        }
        if (h.protocol === 'nzb' && status === 'broken') {
            actions.append(repairAction('Find PAR2 files', () => {
                this.recoveryQuery = h.entry_name;
                window.location.hash = 'par2';
            }));
        }
        detail.append(actions);
    }

    async recheckOne(h) {
        const name = h.entry_name;
        if (!name || this.pending.has(name)) return;
        this.pending.add(name);
        this.showPage(this.page, true);
        const endpoint = this.api + '/repair/health/' + encodeURIComponent(name);
        try {
            // A successful POST only acknowledges the check. Read the stored
            // result until this entry actually finishes, separately from sweeps.
            await this.post(endpoint + '/check');
            for (let attempt = 0; attempt < 30; attempt++) {
                await new Promise(resolve => setTimeout(resolve, 2000));
                const state = await this.fetchJSON(endpoint);
                if (state.status !== 'repairing' && (state.last_checked_at !== h.last_checked_at ||
                    state.status !== h.status || state.dirty !== h.dirty)) {
                    const status = this.checkStatus(state, false);
                    this.toast(`Latest check · ${checkNames[status] || 'Unknown'}`,
                        status === 'healthy' ? 'success' : 'info');
                    return;
                }
            }
            this.toast('The check is still pending. Refresh to see the latest result.', 'info');
        } catch (e) {
            this.toast('Could not confirm the entry check. ' + e.message, 'error');
        } finally {
            this.pending.delete(name);
            this.updateControls();
            this.loadStatus();
            if (this.section === 'attention') this.loadBroken();
        }
    }

    reviewReplacement(entries) {
        if (this.replacing || !entries.length || entries.some(h => !this.entries.includes(h) || !this.replaceable(h))) return;
        const $ = repairElement;
        this.review = entries;
        $('replacementTitle').textContent = entries.length === 1 ? 'Review replacement' : `Replace files in ${entries.length} entries?`;
        $('replacementTargets').replaceChildren(...entries.map(h => {
            const row = repairNode('li', '', h.entry_name);
            for (const file of h.broken_files) {
                if (!file.arr_name || !file.arr_file_id) continue;
                row.append(repairNode('p', 'work-muted', file.arr_name + ' · ' + file.file_name));
            }
            return row;
        }));
        $('replacementError').hidden = true;
        $('replacementDialog').showModal();
    }

    matchesReview(current) {
        if (!Array.isArray(current) || !this.review?.length) return false;
        const byName = new Map(current.map(h => [h.entry_name, h]));
        return this.review.every(before => {
            const now = byName.get(before.entry_name);
            return now && this.replaceable(now) && now.replacement_revision === before.replacement_revision &&
                now.owner_info_hash === before.owner_info_hash &&
                now.last_checked_at === before.last_checked_at && now.fingerprint === before.fingerprint &&
                JSON.stringify(now.broken_files) === JSON.stringify(before.broken_files);
        });
    }

    async replaceEntries() {
        const $ = repairElement;
        const dialog = $('replacementDialog');
        if (!dialog.open || this.replacing || !this.review?.length) return;
        this.replacing = true;
        this.updateControls();
        try {
            if (this.review.some(h => !this.entries.includes(h) || !this.replaceable(h))) {
                throw new Error('The check results changed. Close this review and refresh before trying again.');
            }
            const review = this.review;
            // Catch changes here for immediate feedback. The server checks
            // the same revisions again when it selects the files to replace.
            const current = await this.fetchJSON(this.api + '/repair/health?status=broken');
            if (!dialog.open || this.review !== review) return;
            if (this.latestStatus.active_run || this.statusFailed || !this.matchesReview(current)) {
                throw new Error('The files or their Arr links changed. Close this review and refresh before trying again.');
            }
            const reviews = Object.fromEntries(review.map(h => [h.entry_name, h.replacement_revision]));
            await this.post(this.api + '/repair/fix/reviewed', {reviews});
            dialog.close();
            this.toast('Replacement requested. Check run history for the outcome.', 'info');
            await this.loadStatus();
            await this.loadBroken();
        } catch (error) {
            this.dialogError('replacementError', error.message);
        } finally {
            this.replacing = false;
            this.updateControls();
        }
    }

    dialogError(id, message) {
        const error = repairElement(id);
        error.textContent = message;
        error.hidden = false;
    }

    openRunModal(scope = 'library') {
        const $ = repairElement;
        $('runRepairForm').reset();
        $('checkScope').value = scope;
        $('runProtocol').value = this.config?.skip_nzb_repair ? 'torrent' : 'all';
        $('runAutoRepair').checked = false;
        $('runError').hidden = true;
        this.updateScope();
        $('runRepairModal').showModal();
    }

    updateScope() {
        const $ = repairElement;
        const media = $('checkScope').value === 'media';
        $('mediaScope').hidden = $('mediaScope').disabled = !media;
        $('libraryScope').hidden = $('libraryScope').disabled = media;
        $('runUnrestrictLink').disabled = $('runProtocol').value === 'nzb';
        if (media && $('recheckArr').options.length === 1) this.loadArrs();
        const replace = $('runAutoRepair').checked;
        $('runEffect').classList.toggle('warn', replace);
        $('runEffect').textContent = replace ?
            'Arr can delete broken files in this scope and search for new releases. A replacement is not guaranteed.' :
            'Check file health only. Existing files stay in place.';
        $('runRepairSubmitBtn').classList.toggle('app-primary', !replace);
        $('runRepairSubmitBtn').classList.toggle('work-danger', replace);
        $('runRepairSubmitBtn').textContent = replace ? 'Check and request replacements' : 'Start check';
    }

    async loadArrs() {
        if (this.arrLoading) return;
        this.arrLoading = true;
        try {
            const arrs = await this.fetchJSON(this.api + '/arrs');
            const select = repairElement('recheckArr');
            for (const a of arrs || []) if (a?.name) select.add(new Option(a.name, a.name));
        } catch {
            this.dialogError('runError', 'Could not load Arr services. Automatic matching is still available.');
        } finally { this.arrLoading = false; }
    }

    runRequest() {
        const $ = repairElement;
        const replace = $('runAutoRepair').checked;
        if ($('checkScope').value === 'media') {
            const id = $('recheckMediaId').value.trim();
            if (!id) throw new Error('Enter a media ID.');
            return ['/repair/recheck/media', {arr: $('recheckArr').value, media_id: id, fix: replace}];
        }
        const protocol = $('runProtocol').value;
        return ['/repair/run', {
            auto_repair: replace, protocol, ignore_last_checked: $('runIgnoreLastChecked').checked,
            unrestrict_link: protocol !== 'nzb' && $('runUnrestrictLink').checked
        }];
    }

    async runNow() {
        if (this.starting) return;
        this.starting = true;
        this.updateControls();
        try {
            const [path, body] = this.runRequest();
            await this.post(this.api + path, body);
            repairElement('runRepairModal').close();
            this.toast('Check started. Review run history for results.', 'info');
            await this.loadStatus();
            if (!this.latestStatus.active_run) this.loadBroken();
        } catch (e) {
            this.dialogError('runError', e.message);
        } finally {
            this.starting = false;
            this.updateControls();
        }
    }

    async stopRun() {
        const button = repairElement('stopRunBtn');
        button.disabled = true;
        try {
            await this.post(this.api + '/repair/stop');
            this.toast('Stop requested.', 'info');
            await this.loadStatus();
        } catch (e) {
            this.toast('Could not stop this run. ' + e.message, 'error');
            button.disabled = false;
        }
    }

    openClearStateModal() {
        const $ = repairElement;
        $('clearStateError').hidden = true;
        $('clearStateOptions').replaceChildren(...Object.entries(healthNames).map(([key, label]) => {
            const field = repairNode('label', 'work-check');
            const input = repairNode('input');
            input.type = 'checkbox';
            input.name = 'repair_state';
            input.value = key;
            field.append(input, document.createTextNode(`${label} (${this.latestStatus.health_counts?.[key] || 0})`));
            return field;
        }));
        $('clearStateModal').showModal();
    }

    async clearState() {
        const button = repairElement('clearStateSubmitBtn');
        const statuses = new FormData(repairElement('clearStateForm')).getAll('repair_state');
        if (!statuses.length) return this.dialogError('clearStateError', 'Choose at least one status.');
        button.disabled = true;
        try {
            const res = await this.post(this.api + '/repair/clear-state', {statuses});
            const result = await res.json();
            repairElement('clearStateModal').close();
            this.toast('Saved results cleared · ' + result.cleared, 'success');
            await this.loadStatus();
        } catch (error) {
            this.dialogError('clearStateError', error.message);
        } finally { button.disabled = false; }
    }

    async clearHistory() {
        if (!window.confirm('Clear all finished runs from history? Saved health checks and active runs will stay in place.')) return;
        try {
            const res = await fetch(this.api + '/repair/runs', {method: 'DELETE'});
            if (!res.ok) throw new Error();
            await this.loadHistory();
        } catch {
            this.toast('Could not clear run history.', 'error');
        }
    }

    async loadHistory() {
        const revision = ++this.historyRevision;
        const list = repairElement('runList');
        if (!list.childElementCount) list.append(repairNode('p', 'work-empty', 'Loading run history…'));
        try {
            const runs = await this.fetchJSON(this.api + '/repair/runs');
            if (revision !== this.historyRevision) return;
            list.replaceChildren();
            if (!runs?.length) list.append(repairNode('p', 'work-empty', 'No runs recorded yet.'));
            for (const run of runs || []) {
                const row = repairNode('details', 'work-row history-row');
                const summary = repairNode('summary');
                const title = run.source?.startsWith('fix-broken') ? 'Replacement' :
                    run.trigger === 'scheduled' ? 'Scheduled check' : 'Manual check';
                const stats = run.stats || {};
                const duration = repairTime(run.completed_at) ? this.formatDuration(Date.parse(run.completed_at) - Date.parse(run.started_at)) : '';
                const label = repairNode('span', '', title);
                label.append(repairNode('span', 'work-muted', [repairTime(run.started_at), duration, `${stats.probed || 0} checked`,
                    `${stats.broken || 0} broken`, `${stats.repaired || 0} repaired`].filter(Boolean).join(' · ')));
                const badge = repairNode('span', 'work-tag', run.status || 'Unknown');
                badge.dataset.tone = ({completed:'good', failed:'bad', cancelled:'warn', running:'busy'})[run.status] || '';
                summary.append(label, badge);
                const extra = repairNode('div', 'repair-metrics');
                this.renderRunStats(extra, stats);
                row.append(summary, extra, repairNode('p', 'work-muted', [run.source, run.id].filter(Boolean).join(' · ')));
                if (run.error || run.cancel_reason) row.append(repairNode('p', 'work-danger', run.error || run.cancel_reason));
                list.append(row);
            }
        } catch {
            if (revision === this.historyRevision) list.replaceChildren(repairNode('p', 'work-empty', 'Run history unavailable. Try refreshing.'));
        }
    }

    renderRunStats(container, stats) {
        const fields = {candidates:'Candidates', skipped_fresh:'Skipped', probed:'Checked', healthy:'Healthy',
            broken:'Broken', unknown:'Unknown', repaired:'Repaired', cleared:'Cleared', repair_failed:'Repair failed', repair_pending:'Pending'};
        container.replaceChildren(...Object.entries(fields).map(([key, label]) =>
            repairNode('span', '', `${label} · ${stats[key] || 0}`)));
    }

    async post(url, data) {
        const options = {method: 'POST'};
        if (data) {
            options.headers = {'Content-Type': 'application/json'};
            options.body = JSON.stringify(data);
        }
        const response = await fetch(url, options);
        if (!response.ok) throw new Error((await response.text()).slice(0, 500) || 'Request failed (HTTP ' + response.status + ').');
        return response;
    }

    toast(message, type = 'info') {
        const feedback = repairElement('repairFeedback');
        feedback.textContent = message;
        feedback.classList.toggle('warn', type === 'error');
        feedback.hidden = false;
    }

    async loadCleanup() {
        const list = document.getElementById('cleanupWorkList');
        if (!list) return;
        const revision = this.cleanupRevision = (this.cleanupRevision || 0) + 1;
        try {
            const data = await this.fetchJSON(`${this.api}/cleanup/workflows`);
            if (this.cleanupRevision !== revision) return;
            document.getElementById('cleanupStatus').textContent = data.total ? `${data.total} cleanup item(s) retained` : 'No pending cleanup.';
            list.replaceChildren();
            for (const item of data.active || []) {
                const row = document.createElement('div');
                row.className = 'work-row recovery-row';
                const title = document.createElement('p');
                title.className = 'font-medium break-all';
                title.textContent = item.name || item.key;
                const detail = document.createElement('p');
                detail.className = 'text-sm break-all';
                detail.textContent = `${item.state} · attempt ${item.attempts} · ${String(item.reason || 'waiting').replaceAll('_', ' ')}${item.next_at && !item.next_at.startsWith('0001') ? ` · next check ${new Date(item.next_at).toLocaleString()}` : ''}`;
                const path = document.createElement('p');
                path.className = 'text-xs font-mono break-all';
                path.textContent = item.saved_path || '';
                row.append(title, detail, path);
                for (const action of ['retry', 'reconcile']) {
                    const button = document.createElement('button');
                    button.className = 'app-button';
                    button.textContent = action === 'retry' ? 'Retry saved cleanup' : 'Reconcile verified leftovers';
                    button.disabled = item.state === 'running';
                    button.addEventListener('click', () => this.resolveCleanup(item, action, button));
                    row.append(button);
                }
                list.append(row);
            }
            const history = document.getElementById('cleanupHistory');
            history.replaceChildren();
            if (!data.history?.length) history.textContent = 'No recent checkpoints.';
            for (const item of data.history || []) {
                const line = document.createElement('p');
                line.textContent = `${item.key} · ${item.state} · ${item.decisions?.length || 0} operator decision(s)`;
                history.append(line);
            }
        } catch (error) {
            if (this.cleanupRevision !== revision) return;
            list.replaceChildren();
            document.getElementById('cleanupStatus').textContent = `Cleanup status unavailable: ${error.message}`;
        }
    }

    async resolveCleanup(item, action, button) {
        const message = action === 'retry'
            ? 'Retry this item using its original cleanup policy and safeguards?'
            : 'Verify the saved provider IDs and reconcile absent outputs or empty owned staging folders? Existing media and uncertain provider transfers remain protected.';
        if (!window.confirm((item.name || item.key) + '\n\n' + message)) return;
        button.disabled = true;
        const bytes = new Uint8Array(16);
        if (!globalThis.crypto?.getRandomValues) { this.toast("Recovery actions require browser cryptographic support.", "error"); button.disabled = false; return; }
        globalThis.crypto.getRandomValues(bytes);
        bytes[6] = (bytes[6] & 15) | 64;
        bytes[8] = (bytes[8] & 63) | 128;
        const hex = Array.from(bytes, b => b.toString(16).padStart(2, '0')).join('');
        const requestId = `${hex.slice(0, 8)}-${hex.slice(8, 12)}-${hex.slice(12, 16)}-${hex.slice(16, 20)}-${hex.slice(20)}`;

        try {
            const response = await fetch(`${this.api}/cleanup/workflows/${encodeURIComponent(item.key)}/resolve`, {
                method: 'POST', credentials: 'same-origin', headers: {'Content-Type': 'application/json'},
                body: JSON.stringify({incarnation: item.incarnation, revision: item.revision, request_id: requestId, action}),
            });
            if (!response.ok) throw new Error(await response.text() || `HTTP ${response.status}`);
            this.toast('Cleanup recovery scheduled.', 'success');
        } catch (error) { this.toast(error.message, 'error'); }
        await this.loadCleanup();
    }

    formatBytes(n) {
        if (!n || n < 0) return '-';
        const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB'];
        let i = 0;
        let v = n;
        while (v >= 1024 && i < units.length - 1) { v /= 1024; i++; }
        return `${v.toFixed(v >= 10 || i === 0 ? 0 : 1)} ${units[i]}`;
    }

    formatDuration(ms) {
        if (!ms || ms < 0) return '-';
        const s = Math.round(ms / 1000);
        if (s < 60) return `${s}s`;
        const m = Math.floor(s / 60);
        const r = s % 60;
        return `${m}m ${r}s`;
    }

    async fetchJSON(url) {
        const res = await fetch(url, {credentials: 'same-origin'});
        if (!res.ok) throw new Error(`HTTP ${res.status}`);
        return res.json();
    }

}

window.RepairManager = RepairManager;

class PAR2RecoveryManager {
    constructor(api) {
        this.api = api;
        this.cursor = '';
        this.targets = new Map();
        this.searchRevision = 0;
        this.jobsRevision = 0;
        this.query = '';
        this.timer = null;
        this.stopped = false;
        document.getElementById('par2SearchBtn').addEventListener('click', () => this.search(true));
        document.getElementById('par2MoreBtn').addEventListener('click', () => this.search(false));
        document.getElementById('par2RefreshBtn').addEventListener('click', () => this.loadJobs());
        document.getElementById('par2Form').addEventListener('submit', (event) => { event.preventDefault(); this.review(); });
        const search = repairElement('par2Search');
        search.addEventListener('input', () => this.resetTargets());
        search.addEventListener('keydown', e => {
            if (e.key === 'Enter') { e.preventDefault(); this.search(true); }
        });
        repairElement('par2Target').addEventListener('change', () => { repairElement('par2Source').value = ''; });
        repairElement('confirmRecovery').addEventListener('click', () => {
            const dialog = repairElement('par2Dialog');
            if (!dialog.open) return;
            dialog.close();
            if (this.reviewed !== this.targets.get(repairElement('par2Target').value)) {
                this.status('The target changed. Review the selected file again.');
                return;
            }
            this.start();
        });
        this.loadJobs();
    }

    status(message) { document.getElementById('par2Status').textContent = message; }

    async request(path, options = {}) {
        const response = await fetch(`${this.api}/usenet/recovery/${path}`, {...options, credentials: 'same-origin'});
        let data;
        try { data = await response.json(); } catch { throw new Error(`Recovery request failed (HTTP ${response.status}).`); }
        if (!response.ok) throw new Error(data.error || `Recovery request failed (HTTP ${response.status}).`);
        return data;
    }

    resetTargets() {
        this.searchRevision++;
        this.cursor = '';
        this.targets.clear();
        repairElement('par2Target').replaceChildren();
        repairElement('par2Source').value = '';
        repairElement('par2MoreBtn').classList.add('hidden');
        repairElement('par2SearchBtn').disabled = false;
        this.status('Search to select a file.');
    }

    review() {
        const file = this.targets.get(repairElement('par2Target').value);
        if (!file) return this.status('Find and select an existing file first.');
        const source = repairElement('par2Source').files?.[0];
        if (source && source.size > 16 * 1024 * 1024) return this.status('The original NZB must be no larger than 16 MiB.');
        this.reviewed = file;
        repairElement('par2Choice').textContent = [file.nzb, file.file, source?.name || 'Use saved NZB'].join(' · ');
        repairElement('par2Dialog').showModal();
    }

    async search(reset) {
        const query = document.getElementById('par2Search').value.trim();
        if (query.length < 2) { this.status('Enter at least two characters from the NZB name.'); return; }
        const selected = document.getElementById('par2Target').value;
        if (reset || query !== this.query) { this.cursor = ''; this.targets.clear(); document.getElementById('par2Target').replaceChildren(); }
        this.query = query;
        const revision = ++this.searchRevision;
        const button = document.getElementById('par2SearchBtn');
        const more = document.getElementById('par2MoreBtn');
        button.disabled = true;
        more.disabled = true;
        this.status('Finding existing files…');
        try {
            for (let page = 0; page < 3; page++) {
                const data = await this.request(`targets?q=${encodeURIComponent(query)}&after=${encodeURIComponent(this.cursor)}`);
                if (revision !== this.searchRevision || this.stopped) return;
                for (const item of data.items || []) this.targets.set(JSON.stringify([item.nzb_id, item.file]), item);
                this.cursor = data.next || '';
                if (!this.cursor || this.targets.size >= 50) break;
            }
            const select = document.getElementById('par2Target');
            select.replaceChildren();
            for (const [key, item] of this.targets) {
                const option = document.createElement('option');
                option.value = key;
                option.textContent = `${item.nzb} — ${item.file}`;
                select.append(option);
            }
            if (this.targets.has(selected)) select.value = selected;
            else document.getElementById('par2Source').value = '';
            document.getElementById('par2MoreBtn').classList.toggle('hidden', !this.cursor);
            this.status(this.targets.size ? 'Select a file and its original NZB, then start recovery.' : this.cursor ? 'No matches in this page. Continue searching or use a more specific NZB name.' : 'No matching supported plain files were found.');
        } catch (error) { if (revision === this.searchRevision) this.status(error.message); }
        finally { if (revision === this.searchRevision) { button.disabled = false; more.disabled = false; } }
    }

    async start() {
        const target = this.targets.get(document.getElementById('par2Target').value);
        if (!target) { this.status('Find and select an existing file first.'); return; }
        const source = document.getElementById('par2Source').files?.[0];
        if (source && source.size > 16 * 1024 * 1024) { this.status('The original NZB must be no larger than 16 MiB.'); return; }
        const form = new FormData();
        form.append('nzb_id', target.nzb_id);
        form.append('file', target.file);
        if (source) form.append('source', source);
        const button = document.getElementById('par2StartBtn');
        button.disabled = true;
        try {
            await this.request('jobs', {method: 'POST', body: form});
            document.getElementById('par2Source').value = '';
            this.status('Recovery queued.');
            await this.loadJobs();
        } catch (error) { this.status(error.message); }
        finally { button.disabled = false; }
    }

    async cancel(id, button) {
        button.disabled = true;
        try { await this.request(`jobs/${encodeURIComponent(id)}`, {method: 'DELETE'}); await this.loadJobs(); }
        catch (error) { this.status(error.message); button.disabled = false; }
    }

    async loadJobs() {
        clearTimeout(this.timer);
        if (this.stopped) return;
        const revision = ++this.jobsRevision;
        try {
            const data = await this.request('jobs');
            if (this.stopped || revision !== this.jobsRevision) return;
            const jobs = data.jobs || [];
            this.renderJobs(jobs);
            const active = jobs.some(job => job.state === 'queued' || job.state === 'running');
            if (active) this.timer = setTimeout(() => this.loadJobs(), 2000);
            if (!jobs.length) repairElement('par2Jobs').append(repairNode('p', 'work-empty', 'No recovery jobs yet.'));
        } catch (error) { if (!this.stopped && revision === this.jobsRevision) this.status(error.message); }
    }

    renderJobs(jobs) {
        const list = document.getElementById('par2Jobs');
        list.replaceChildren();
        for (const job of jobs) {
            const row = document.createElement('div');
            row.className = 'work-row recovery-row';
            const title = document.createElement('p');
            title.className = 'font-medium break-all';
            title.textContent = job.file;
            const detail = document.createElement('p');
            detail.className = 'text-sm';
            detail.textContent = `${job.state} · ${job.stage} · ${(Math.max(0, Number(job.read_bytes) || 0) / 1048576).toFixed(1)} MiB read`;
            row.append(title, detail);
            if (job.reason) { const reason = document.createElement('p'); reason.className = 'text-sm break-all'; reason.textContent = job.reason; row.append(reason); }
            if (job.state === 'queued' || job.state === 'running') {
                const button = document.createElement('button');
                button.type = 'button'; button.className = 'app-button'; button.textContent = 'Cancel recovery';
                button.addEventListener('click', () => this.cancel(job.id, button));
                row.append(button);
            }
            list.append(row);
        }
    }
}
window.PAR2RecoveryManager = PAR2RecoveryManager;
