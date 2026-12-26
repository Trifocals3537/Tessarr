// Setup Wizard JavaScript
class SetupWizard {
    constructor() {
        this.currentStep = 1;
        this.setupState = {
            step1: {}, // Authentication
            step2: {}, // Debrid
            step3: {}, // Usenet
            step4: {}, // Download Folder
            step5: {}, // Mount System
            step6: {}, // Overview
        };

        this.refs = {
            loadingState: document.getElementById('loading-state'),
            errorState: document.getElementById('error-state'),
            errorMessage: document.getElementById('error-message'),
        };

        this.init();
    }

    init() {
        this.initializeWizard();
    }

    async initializeWizard() {
        try {
            // Load existing config to populate fields
            await this.loadExistingConfig();

            this.hideLoading();
            this.setupEventListeners();
            this.toggleMountOptions();
            this.showStep(this.currentStep);
        } catch (error) {
            console.error('Initialization error:', error);
            this.showError('Failed to initialize setup wizard: ' + error.message);
            this.hideLoading();
        }
    }

    async loadExistingConfig() {
        try {
            const response = await window.tessarrUtils.fetcher('/api/config');
            if (response.ok) {
                const config = await response.json();
                this.populateFields(config);
            }
        } catch (error) {
            console.error('Failed to load config:', error);
            // Continue without pre-populating
        }
    }

    populateFields(config) {
		const redactedSecret = '__TESSARR_REDACTED__';
        // Populate authentication fields
        if (config.auth_username) {
            document.getElementById('auth-username').value = config.auth_username;
        }

        // Populate debrid fields if exists
        if (config.debrids && config.debrids.length > 0) {
            const debrid = config.debrids[0];
            document.getElementById('debrid-provider').value = debrid.provider || '';
			const apiKey = document.getElementById('debrid-api-key');
			if (debrid.api_key === redactedSecret) {
				apiKey.placeholder = 'Configured — re-enter to rerun setup';
			} else {
				apiKey.value = debrid.api_key || '';
			}
        }

        // Populate usenet fields if exists
		if (config.usenet?.providers?.length > 0) {
			const usenet = config.usenet.providers[0];
            document.getElementById('usenet-host').value = usenet.host || '';
            document.getElementById('usenet-port').value = usenet.port || '';
            document.getElementById('usenet-username').value = usenet.username || '';
			const password = document.getElementById('usenet-password');
			if (usenet.password === redactedSecret) {
				password.placeholder = 'Configured — re-enter to rerun setup';
			} else {
				password.value = usenet.password || '';
			}
            document.getElementById('usenet-max-connections').value = usenet.max_connections || '';
			document.getElementById('usenet-max-connections-per-reader').value = config.usenet.max_connections || '';
            document.getElementById('usenet-ssl').checked = !!usenet.ssl;
        }

        // Populate download folder
        if (config.download_folder) {
            document.getElementById('download-folder').value = config.download_folder;
        }

        const mount = config.mount;
        if (mount) {
            const selected = Array.from(document.getElementsByName('mount_type')).find(el => el.value === mount.type);
            if (selected) selected.checked = true;
            document.getElementById('mount-path').value = mount.mount_path || '';
            document.getElementById('cache-dir').value = mount[mount.type]?.cache_dir || '';
            document.getElementById('rclone-buffer-size').value = mount.rclone?.buffer_size || '';
        }
    }

    setupEventListeners() {
        const steps = document.getElementById('setup-steps');
        const next = {auth: this.handleAuthNext, debrid: this.handleDebridNext, usenet: this.handleUsenetNext,
            download: this.handleDownloadNext, mount: this.handleMountNext};
        for (const [id, handler] of Object.entries(next)) {
            document.getElementById(id + '-form').addEventListener('submit', event => {
                event.preventDefault();
                handler.call(this);
            });
        }
        steps.querySelectorAll('[id$="-back-btn"]').forEach(button =>
            button.addEventListener('click', () => this.goToStep(this.currentStep - 1)));
        document.getElementById('skip-auth-btn')?.addEventListener('click', () => this.handleSkipAuth());
        document.getElementById('skip-debrid-btn').addEventListener('click', () => this.handleSkipDebrid());
        document.getElementById('skip-usenet-btn').addEventListener('click', () => this.handleSkipUsenet());
        steps.querySelectorAll('[name="mount_type"]').forEach(radio =>
            radio.addEventListener('change', () => this.toggleMountOptions()));
        steps.querySelectorAll('[data-edit]').forEach(button => button.addEventListener('click', () => {
            this.editing = true;
            this.currentStep = Number(button.dataset.edit);
            this.showStep(this.currentStep);
        }));
        document.getElementById('finish-btn').addEventListener('click', () => this.handleFinish());
        steps.addEventListener('input', () => this.markDirty());
        window.addEventListener('beforeunload', e => {
            if (!this.dirty) return;
            e.preventDefault();
            e.returnValue = true;
        });
    }

    markDirty() {
        this.dirty = true;
        document.getElementById('setup-status').textContent = 'Unsaved setup';
    }

    hideLoading() {
        this.refs.loadingState.classList.add('hidden');
    }

    showError(message) {
        this.refs.errorMessage.textContent = message;
        this.refs.errorState.classList.remove('hidden');
        this.refs.errorState.scrollIntoView({block: 'nearest'});
    }

    hideError() {
        this.refs.errorState.classList.add('hidden');
    }

    goToStep(step) {
        if (step > this.currentStep) {
            this.markDirty();
            // Editing from review returns there after validation, unless the
            // only configured provider was skipped and another is needed.
            if (this.editing && (this.hasDebridConfigured() || this.hasUsenetConfigured())) step = 6;
        } else {
            this.editing = false;
        }
        this.currentStep = step;
        this.showStep(step);
    }

    showStep(step) {
        this.hideError();
        const panel = document.getElementById('step-' + step);
        document.querySelectorAll('.setup-step').forEach(s => s.classList.toggle('hidden', s !== panel));
        document.getElementById('setup-progress').textContent = 'Step ' + step + ' of 6';
        document.querySelectorAll('.setup-rail li').forEach((item, i) => {
            item.classList.toggle('done', i + 1 < step);
            if (i + 1 === step) item.setAttribute('aria-current', 'step');
            else item.removeAttribute('aria-current');
        });
        if (step === 3) {
            const optional = this.hasDebridConfigured();
            document.getElementById('skip-usenet-btn').hidden = !optional;
            document.getElementById('usenet-help').textContent = optional
                ? 'Your debrid account is ready for review. Add an NNTP server or skip Usenet.'
                : 'You skipped debrid. Add an NNTP server to continue, or go back to connect a debrid account.';
        }
        if (step === 6) {
            this.editing = false;
            this.populateOverview();
        } else {
            panel.querySelector('[type="submit"]').textContent = step === 5 || this.editing ? 'Review setup' : 'Continue';
        }
        panel.querySelector('h2').focus({preventScroll: true});
        window.scrollTo(0, 0);
    }

    handleAuthNext() {
        const username = document.getElementById('auth-username').value.trim();
        const password = document.getElementById('auth-password').value;
        const confirmPassword = document.getElementById('auth-confirm-password').value;

        if (!username || !password) return this.showError('Enter a username and password to continue.');
        if (password !== confirmPassword) return this.showError('Passwords do not match.');
        const bytes = new TextEncoder();
        if (bytes.encode(username).length > 128) return this.showError('Use a username of up to 128 bytes.');
        const length = bytes.encode(password).length;
        if (length < 6 || length > 72) return this.showError('Use a password of 6 to 72 bytes.');
        this.setupState.step1 = {username, password, skip_auth: false};
        this.goToStep(2);
    }

    handleSkipAuth() {
        this.setupState.step1 = {skip_auth: true};
        this.goToStep(2);
    }

    handleDebridNext() {
        const provider = document.getElementById('debrid-provider').value;
        const apiKey = document.getElementById('debrid-api-key').value.trim();

        if (!provider) {
            this.showError('Please select a debrid provider');
            return;
        }
        if (!apiKey) {
            this.showError('API key is required');
            return;
        }

        this.setupState.step2 = {
            provider: provider,
            api_key: apiKey,
        };

        this.goToStep(3);
    }

    handleSkipDebrid() {
        this.setupState.step2 = {skip_debrid: true};
        this.goToStep(3);
    }

    handleUsenetNext() {
        const host = document.getElementById('usenet-host').value.trim();
        const port = document.getElementById('usenet-port').value.trim();
        const username = document.getElementById('usenet-username').value.trim();
        const password = document.getElementById('usenet-password').value;
        const maxConnections = document.getElementById('usenet-max-connections').value.trim();
        const maxConnectionsPerReader = document.getElementById('usenet-max-connections-per-reader').value.trim();
        const useSSL = document.getElementById('usenet-ssl').checked;

        if (!host || !username || !password) return this.showError('Enter the server host, username and password.');
        const inRange = (value, max) => Number.isInteger(Number(value)) && Number(value) >= 1 && Number(value) <= max;
        if (!inRange(port, 65535)) return this.showError('Use a port between 1 and 65535.');
        if (maxConnections && !inRange(maxConnections, 100)) return this.showError('Use 1 to 100 total connections.');
        if (maxConnectionsPerReader && !inRange(maxConnectionsPerReader, 50)) return this.showError('Use 1 to 50 connections per stream.');
        this.setupState.step3 = {
            host, port: Number(port), username, password, ssl: useSSL,
            max_connections: Number(maxConnections) || 30,
            reader_connections: Number(maxConnectionsPerReader) || 15,
            skip_usenet: false
        };
        this.goToStep(4);
    }

    handleSkipUsenet() {
        this.setupState.step3 = {skip_usenet: true};
        if (!this.ensureProviderRequirement()) {
            return;
        }

        this.goToStep(4);
    }

    handleDownloadNext() {
        const downloadFolder = document.getElementById('download-folder').value.trim();

        if (!downloadFolder) {
            this.showError('Download folder is required');
            return;
        }

        this.setupState.step4 = {
            download_folder: downloadFolder,
        };

        this.goToStep(5);
    }

    hasDebridConfigured() {
        return Boolean(
            this.setupState.step2 &&
            !this.setupState.step2.skip_debrid &&
            this.setupState.step2.provider &&
            this.setupState.step2.api_key
        );
    }

    hasUsenetConfigured() {
        return Boolean(
            this.setupState.step3 &&
            !this.setupState.step3.skip_usenet &&
            this.setupState.step3.host &&
            this.setupState.step3.port &&
            this.setupState.step3.username &&
            this.setupState.step3.password
        );
    }

    ensureProviderRequirement() {
        if (this.hasDebridConfigured() || this.hasUsenetConfigured()) {
            return true;
        }

        this.showError('Please configure at least one Debrid or Usenet provider before continuing.');
        return false;
    }

    toggleMountOptions() {
        const type = document.querySelector('input[name="mount_type"]:checked').value;
        document.getElementById('mount-path-container').hidden = type === 'none';
        document.getElementById('mount-path').required = type !== 'none';
        document.getElementById('cache-dir-container').hidden = type !== 'dfs' && type !== 'rclone';
        document.getElementById('cache-dir').required = type === 'dfs';
        document.getElementById('cache-help').textContent = type === 'dfs'
            ? 'DFS needs a writable directory for file chunks.' : 'Optional. Leave blank to use the configured Rclone cache.';
        document.getElementById('rclone-options').classList.toggle('hidden', type !== 'rclone');
    }

    handleMountNext() {
        const type = document.querySelector('input[name="mount_type"]:checked').value;
        const path = document.getElementById('mount-path').value.trim();
        const cache = document.getElementById('cache-dir').value.trim();
        const buffer = document.getElementById('rclone-buffer-size').value.trim();
        if (type !== 'none' && !path) return this.showError('Enter a mount path.');
        if (type === 'dfs' && !cache) return this.showError('Enter a cache directory for DFS.');
        const mount = {mount_type: type};
        if (type !== 'none') mount.mount_path = path;
        if ((type === 'dfs' || type === 'rclone') && cache) mount.cache_dir = cache;
        if (type === 'rclone' && buffer) mount.rclone_buffer_size = buffer;
        this.setupState.step5 = mount;
        this.goToStep(6);
    }

    populateOverview() {
        const {step1: auth, step2: debrid, step3: usenet, step4: downloads, step5: mount} = this.setupState;
        const summary = (id, lines) => {
            document.getElementById('overview-' + id).textContent = lines.filter(Boolean).join('\n');
        };
        summary('auth', [auth.skip_auth ? 'Sign-in disabled' : auth.username]);
        summary('debrid', [debrid.skip_debrid ? 'Skipped' : document.getElementById('debrid-provider').selectedOptions[0].text]);
        summary('usenet', usenet.skip_usenet ? ['Skipped'] : [
            usenet.host + ':' + usenet.port + (usenet.ssl ? ' · SSL' : ' · No SSL'),
            usenet.username + ' · ' + usenet.max_connections + ' connections · ' + usenet.reader_connections + ' per stream'
        ]);
        summary('download', [downloads.download_folder]);
        const names = {dfs: 'DFS', rclone: 'Rclone', external_rclone: 'External Rclone', none: 'No mount'};
        summary('mount', [names[mount.mount_type], mount.mount_path,
            mount.cache_dir && 'Cache · ' + mount.cache_dir,
            mount.rclone_buffer_size && 'Buffer · ' + mount.rclone_buffer_size]);
    }

    async handleFinish() {
        const finishBtn = document.getElementById('finish-btn');
        const finishBtnText = document.getElementById('finish-btn-text');
        const finishBtnLoading = document.getElementById('finish-btn-loading');

        if (this.currentStep !== 6 || finishBtn.disabled || !this.ensureProviderRequirement()) return;
        this.hideError();
        document.getElementById('setup-steps').inert = true;
        finishBtn.disabled = true;
        finishBtnText.classList.add('hidden');
        finishBtnLoading.classList.remove('hidden');

        try {
            const setupData = {
                auth: this.setupState.step1,
                debrid: this.setupState.step2,
                usenet: this.setupState.step3,
                download: this.setupState.step4,
                mount: this.setupState.step5,
            };

            const response = await window.tessarrUtils.fetcher('/api/setup/complete', {
                method: 'POST',
                headers: {'Content-Type': 'application/json'},
                body: JSON.stringify(setupData),
            });

            if (!response.ok) {
                const errorData = await response.json().catch(() => ({error: 'Failed to complete setup'}));
                throw new Error(errorData.error || 'Failed to complete setup');
            }

            const data = await response.json();
            if (!data.success) throw new Error('Could not confirm setup. Check the settings and try again.');
            this.dirty = false;
            document.getElementById('setup-status').textContent = 'Saved';
            window.tessarrUtils.createToast('Setup saved. Tessarr is restarting.', 'success');

            setTimeout(() => {
                window.location.href = window.tessarrUtils.joinURL(window.urlBase, '/');
            }, 1500);

        } catch (error) {
            document.getElementById('setup-steps').inert = false;
            this.showError(error.message || 'Failed to complete setup');
            finishBtn.disabled = false;
            finishBtnText.classList.remove('hidden');
            finishBtnLoading.classList.add('hidden');
        }
    }
}
