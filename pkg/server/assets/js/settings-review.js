// Compare two form snapshots, never a rendered form against the raw config.
// PATCH preserves unrepresented fields. RFC 7396 replaces arrays as a unit.
function settingsPatch(before, after) {
    const patch = Object.create(null);
    for (const key of new Set([...Object.keys(before), ...Object.keys(after)])) {
        const old = before[key];
        const value = after[key];
        if (!Object.hasOwn(after, key)) {
            patch[key] = null;
        } else if (value && typeof value === 'object' && !Array.isArray(value) &&
                   old && typeof old === 'object' && !Array.isArray(old)) {
            const changes = settingsPatch(old, value);
            if (Object.keys(changes).length) patch[key] = changes;
        } else if (JSON.stringify(old) !== JSON.stringify(value)) {
            patch[key] = value;
        }
    }
    return patch;
}

const settingsGroups = {
    debrids: 'providers', usenet: 'providers', arrs: 'arrs', queue_cleanup: 'arrs',
    notifications: 'notifications', mount: 'mounts', repair: 'repair', strm: 'strm',
    custom_folders: 'general'
};

class SettingsReview {
    constructor(manager) {
        this.manager = manager;
        this.form = manager.refs.configForm;
        this.refs = Object.fromEntries(Array.from(document.querySelectorAll('.settings-page [id]'), el => [el.id, el]));
        const r = this.refs;
        this.links = Array.from(document.querySelectorAll('.settings-nav a'));
        for (const group of document.querySelectorAll('.settings-nav > div')) {
            const menu = document.createElement('optgroup');
            menu.label = group.querySelector('h2').textContent;
            for (const link of group.querySelectorAll('a')) menu.append(new Option(link.textContent, link.dataset.tab));
            r.settingsSelect.append(menu);
        }
        r.settingsSelect.addEventListener('change', () => { location.hash = 'tab-' + r.settingsSelect.value; });
        window.addEventListener('hashchange', () => this.select());
        this.select();
        this.form.addEventListener('submit', e => {
            e.preventDefault();
            if (this.refs.settingsDialog.open) return;
            this.check();
            if (r.saveSettings.disabled) return;
            if (this.restart) this.confirm(false);
            else this.save();
        });
        r.discardSettings.addEventListener('click', () => this.confirm(true));
        r.cancelSettings.addEventListener('click', () => r.settingsDialog.close());
        r.checkSettings.addEventListener('click', () => {
            if (!this.baseline) location.reload();
            else if (this.invalid) this.showInvalid();
            else this.check(true);
        });
        window.addEventListener('focus', () => {
            if (!r.settingsSignIn.hidden && this.dirty && !this.access) this.check(true);
        });
        window.addEventListener('beforeunload', e => {
            if (!this.dirty) return;
            e.preventDefault();
            e.returnValue = true;
        });
    }

    select() {
        const target = this.links.find(a => a.hash === location.hash) || this.links[0];
        for (const a of this.links) {
            if (a === target) a.setAttribute('aria-current', 'location');
            else a.removeAttribute('aria-current');
        }
        for (const panel of this.form.querySelectorAll('[data-tab-content]')) {
            panel.hidden = panel.dataset.tabContent !== target.dataset.tab;
            panel.classList.remove('hidden');
        }
        this.refs.settingsSelect.value = target.dataset.tab;
        window.scrollTo(0, 0);
    }

    ready() {
        this.capture();
        this.username = this.refs['auth-username'].value;
        this.form.inert = false;
        const changed = () => this.check();
        this.form.addEventListener('input', changed);
        this.form.addEventListener('change', changed);
        // Account, server, cleanup rule and folder rows can change without input events.
        new MutationObserver(records => {
            if (records.some(r => [...r.addedNodes, ...r.removedNodes].some(n => n.nodeType === 1))) changed();
        }).observe(this.form, {childList: true, subtree: true});
        this.check();
    }

    loadFailed() {
        this.status('Settings unavailable', 'Reload before editing.', 'error');
        this.refs.checkSettings.hidden = false;
    }

    snapshot() {
        return JSON.parse(JSON.stringify(this.manager.collectFormData()));
    }

    fieldValue(input) {
        if (input.type === 'checkbox' || input.type === 'radio') return input.checked;
        if (input.multiple) return JSON.stringify(Array.from(input.selectedOptions, o => o.value));
        return input.value;
    }

    capture() {
        this.baseline = this.snapshot();
        this.original = new WeakMap();
        for (const input of this.form.querySelectorAll('input, select, textarea')) {
            this.original.set(input, this.fieldValue(input));
        }
    }

    resetAccess() {
        this.refs['auth-username'].value = this.username;
        this.refs['auth-password'].value = this.refs['auth-password-confirm'].value = '';
        this.accessSaved(this.username);
    }

    accessSaved(name) {
        this.username = name;
        this.original.set(this.refs['auth-username'], name);
        this.refs['password-match-indicator'].textContent = '';
        this.check();
    }

    status(title, detail = '', state = '') {
        this.refs.settingsStatus.textContent = title;
        this.refs.settingsDetail.textContent = detail;
        this.refs.settingsBar.dataset.state = state;
    }

    showInvalid() {
        const input = this.invalid;
        const tab = input.closest('[data-tab-content]').dataset.tabContent;
        history.replaceState(null, '', '#tab-' + tab);
        this.select();
        for (const type of ['provider', 'mount']) {
            const attr = 'data-' + type + '-tab';
            const sub = input.closest('[' + attr + '-content]')?.getAttribute(attr + '-content');
            if (sub) this.form.querySelector('[' + attr + '="' + sub + '"]').click();
        }
        input.scrollIntoView({block: 'center'});
        input.reportValidity();
    }

    markSections(patch, access) {
        const sections = new Set(Object.keys(patch).map(key =>
            settingsGroups[key] || this.form.elements.namedItem(key)?.closest('[data-tab-content]')?.dataset.tabContent || 'general'));
        if (access) sections.add('auth');
        if (this.invalid) sections.add(this.invalid.closest('[data-tab-content]').dataset.tabContent);
        for (const input of this.form.querySelectorAll('input, select, textarea')) {
            if (input.readOnly || input.type === 'hidden') continue;
            const section = input.closest('[data-tab-content]')?.dataset.tabContent;
            input.toggleAttribute('data-edited', sections.has(section) && this.original.get(input) !== this.fieldValue(input));
        }
        const labels = [];
        this.links.forEach((link, i) => {
            const changed = sections.has(link.dataset.tab);
            const name = link.textContent;
            link.toggleAttribute('data-changed', changed);
            link.setAttribute('aria-label', name + (changed ? ', unsaved' : ''));
            this.refs.settingsSelect.options[i].textContent = name + (changed ? ' • Unsaved' : '');
            if (changed) labels.push(name);
        });
        this.sections = labels.join(', ');
    }

    check(force = false) {
        if (!this.baseline || this.saving) return;
        const r = this.refs;
        const current = this.snapshot();
        const patch = settingsPatch(this.baseline, current);
        const body = JSON.stringify(patch);
        const access = r['auth-username'].value !== this.username ||
            !!(r['auth-password'].value || r['auth-password-confirm'].value);
        const invalid = this.form.querySelector('input:invalid, select:invalid, textarea:invalid');
        if (!force && body === this.body && this.access === access && this.invalid === invalid) return;

        clearTimeout(this.timer);
        this.controller?.abort();
        this.restart = undefined;
        this.body = body;
        this.invalid = invalid;
        this.access = access;
        this.markSections(patch, access);
        this.dirty = !!this.sections;
        r.settingsSignIn.hidden = true;
        r['update-auth-btn'].disabled = r.resetAccess.disabled = !access;
        r.editAccess.hidden = !access;
        r.checkSettings.hidden = !invalid || access;
        r.checkSettings.textContent = invalid ? 'Review field' : 'Check again';
        r.discardSettings.disabled = !this.dirty;
        r.saveSettings.disabled = true;
        r.saveSettings.textContent = 'Save changes';
        if (!this.dirty) return this.status('No unsaved changes', 'Restart requirements are checked as you edit.');
        if (access) return this.status('Unsaved changes · ' + this.sections, 'Update or undo your separate access edits first.', 'warn');
        if (invalid) return this.status('Unsaved changes · ' + this.sections, 'Complete the highlighted field before saving.', 'warn');
        const validation = this.manager.validateConfiguration(current);
        if (!validation.valid) return this.status('Unsaved changes · ' + this.sections, validation.errors[0], 'warn');
        this.status('Unsaved changes · ' + this.sections, 'Checking restart requirements…');
        this.timer = setTimeout(() => this.preview(body), 350);
    }

    async preview(body) {
        const controller = this.controller = new AbortController();
        try {
            const response = await window.tessarrUtils.fetcher('/api/config/preview', {
                method: 'PATCH', body, signal: controller.signal
            });
            if (controller.signal.aborted) return;
            if (response.status === 401 || response.redirected) return this.signInRequired();
            if (!response.ok) {
                const message = response.status === 400 ? await response.text() : '';
                if (controller.signal.aborted) return;
                this.unavailable(message);
                return;
            }
            const result = await response.json();
            if (controller.signal.aborted) return;
            if (typeof result.restart_required !== 'boolean') throw new Error();
            this.restart = result.restart_required;
            this.status('Unsaved changes · ' + this.sections,
                this.restart ? 'Restart required. Review before saving.' : 'Applies live without restarting Tessarr.',
                this.restart ? 'warn' : 'live');
            this.refs.saveSettings.textContent = this.restart ? 'Review restart' : 'Save changes';
            this.refs.saveSettings.disabled = false;
        } catch {
            if (!controller.signal.aborted) this.unavailable();
        }
    }

    signInRequired() {
        this.unavailable('Sign in with your current credentials, then return here to continue. Your edits are still in this tab.');
        this.refs.settingsSignIn.hidden = false;
    }

    unavailable(message) {
        this.restart = undefined;
        this.status('Unsaved changes · ' + this.sections, message || 'Could not check restart requirements. Try again.', 'error');
        this.refs.saveSettings.disabled = true;
        this.refs.checkSettings.hidden = false;
    }

    confirm(discard) {
        const r = this.refs;
        const reviewed = this.body;
        r.settingsTitle.textContent = discard ? 'Discard all changes?' : 'Restart Tessarr?';
        r.settingsSections.textContent = 'Unsaved changes · ' + this.sections;
        r.settingsEffect.textContent = discard
            ? 'This reloads the saved settings and clears all unsaved edits.'
            : 'Saving these changes restarts Tessarr immediately. Active streams and downloads may be interrupted.';
        if (!discard && ['bind_address', 'port', 'url_base'].some(key => Object.hasOwn(JSON.parse(reviewed), key))) {
            r.settingsEffect.textContent += ' You may need to reopen Tessarr at its new address.';
        }
        r.confirmSettings.textContent = discard ? 'Discard changes' : 'Save and restart Tessarr';
        r.confirmSettings.onclick = () => {
            r.settingsDialog.close();
            if (discard) {
                this.dirty = false;
                location.reload();
            } else {
                this.check();
                if (this.body === reviewed && this.restart === true && !r.saveSettings.disabled) this.save();
            }
        };
        r.settingsDialog.showModal();
    }

    async save() {
        const r = this.refs;
        if (this.saving || !this.dirty || typeof this.restart !== 'boolean') return;
        this.saving = this.form.inert = r.saveSettings.disabled = r.discardSettings.disabled = true;
        this.manager.refs.loadingOverlay.classList.remove('hidden');
        try {
            const response = await window.tessarrUtils.fetcher(this.restart ? '/api/config' : '/api/config?restart=deny',
                {method: 'PATCH', body: this.body});
            if (response.status === 401 || response.redirected) {
                this.saving = this.form.inert = r.discardSettings.disabled = false;
                this.signInRequired();
                return;
            }
            if (!response.ok) throw new Error(await response.text());
            const result = await response.json();
            if (result.status !== 'success') throw new Error();
            this.dirty = false;
            if (result.restarted) {
                window.tessarrUtils.createToast('Saved. Tessarr is restarting.', 'success');
                setTimeout(() => location.reload(), 2000);
                return;
            }
            // Forget credentials that were just applied live. Preserve them on
            // subsequent edits using the same placeholder as the initial load.
            for (const input of this.form.querySelectorAll('.arr-config [name$=".token"], [name="mount.external_rclone.rc_password"]')) {
                if (input.value) this.manager.populateSecretInput(input, this.manager.redactedSecret);
            }
            this.capture();
            this.saving = this.form.inert = false;
            this.check(true);
            window.tessarrUtils.createToast('Changes applied live.', 'success');
        } catch (error) {
            this.saving = this.form.inert = r.discardSettings.disabled = false;
            this.unavailable(error.message || 'Could not confirm the save. Check again before retrying.');
        } finally {
            this.manager.refs.loadingOverlay.classList.add('hidden');
        }
    }
}

if (typeof module !== 'undefined') module.exports = {SettingsReview, settingsPatch};
