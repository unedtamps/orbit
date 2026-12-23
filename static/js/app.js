/* Orbit — Shared Alpine.js Components & Vanilla Helpers */

function navSearch() {
    return {
        open: false,
        query: '',
        filter: 'all',
        suggestions: [],
        timer: null,
        seq: 0,
        toggle() {
            this.open = !this.open;
            if (this.open) {
                this.$nextTick(() => this.$refs.searchInput && this.$refs.searchInput.focus());
            }
        },
        close() {
            this.open = false;
        },
        onKeydown(e) {
            if (e.key === '/' && !this.open && !['INPUT', 'TEXTAREA'].includes(document.activeElement?.tagName)) {
                e.preventDefault();
                this.toggle();
            } else if (e.key === 'Escape' && this.open) {
                this.close();
            }
        },
        apiType() {
            if (this.filter === 'actor' || this.filter === 'director' || this.filter === 'person') return 'person';
            if (this.filter === 'movie' || this.filter === 'tv') return this.filter;
            return 'all';
        },
        setFilter(f) {
            this.filter = f;
            clearTimeout(this.timer);
            if (this.query.trim().length >= 2) this.runSearch();
        },
        onInput() {
            clearTimeout(this.timer);
            const q = this.query.trim();
            if (q.length < 2) {
                this.suggestions = [];
                return;
            }
            this.timer = setTimeout(() => this.runSearch(), 220);
        },
        async runSearch() {
            const q = this.query.trim();
            if (q.length < 2) {
                this.suggestions = [];
                return;
            }
            const seq = ++this.seq;
            try {
                const resp = await fetch('/api/search?q=' + encodeURIComponent(q) + '&page=1&type=' + this.apiType());
                if (!resp.ok) return;
                const data = await resp.json();
                if (seq !== this.seq) return;
                this.suggestions = this.applyFilter(data.results || []).slice(0, 8);
            } catch (_) {}
        },
        applyFilter(results) {
            const f = this.filter;
            if (f === 'movie' || f === 'tv') return results.filter(r => r.media_type === f);
            if (f === 'actor') return results.filter(r => r.media_type === 'person' && this.hasDepartment(r, 'acting'));
            if (f === 'director') return results.filter(r => r.media_type === 'person' && this.hasDepartment(r, 'directing'));
            if (f === 'person') return results.filter(r => r.media_type === 'person');
            return results.filter(r => r.media_type === 'movie' || r.media_type === 'tv' || r.media_type === 'person');
        },
        hasDepartment(item, dept) {
            return (item.known_for_department || '').toLowerCase().indexOf(dept) !== -1;
        },
        roleLabel(item) {
            const dept = item.known_for_department || '';
            const lower = dept.toLowerCase();
            if (lower.indexOf('acting') !== -1) return 'Actor';
            if (lower.indexOf('directing') !== -1) return 'Director';
            return dept || 'Artist';
        },
        suggestionHref(item) {
            if (item.media_type === 'person') return '/person/' + item.id;
            return (item.media_type === 'tv' ? '/tv/' : '/movie/') + item.id;
        },
        suggestionThumb(item) {
            if (item.media_type === 'person') {
                return item.profile_path ? 'https://image.tmdb.org/t/p/w185' + item.profile_path : '/static/favicon.svg';
            }
            if (item.backdrop_path) return 'https://image.tmdb.org/t/p/w300' + item.backdrop_path;
            if (item.poster_path) return 'https://image.tmdb.org/t/p/w185' + item.poster_path;
            return '/static/favicon.svg';
        },
        suggestionSub(item) {
            if (item.media_type === 'person') {
                const role = this.roleLabel(item);
                const known = (item.known_for || []).map(k => k.title || k.name).filter(Boolean)[0];
                return known ? role + ' · ' + known : role;
            }
            const date = item.release_date || item.first_air_date || '';
            return (item.media_type === 'tv' ? 'Series' : 'Film') + (date ? ' · ' + date.substring(0, 4) : '');
        }
    };
}

function homeCatalog() {
    return {
        loading: true,
        error: '',
        spotlight: [],
        activeSlide: 0,
        slideEpoch: 0,
        heroMuted: localStorage.getItem('orbit_hero_muted') === '1',
        heroSrc: '',
        heroTimer: null,
        touchStartX: 0,
        touchStartY: 0,
        shelves: [],
        directors: [],
        activeVideo: null,
        async init() {
            try {
                const resp = await fetch('/api/catalog/home');
                const data = await resp.json();
                if (!resp.ok) {
                    this.error = data.error || 'Failed to load catalog';
                } else {
                    this.spotlight = (data.spotlight || []).slice(0, 10);
                    this.shelves = data.shelves || [];
                    this.directors = data.directors || [];
                    this.updateHeroSrc();
                    this.startHeroRotation();
                }
            } catch (e) {
                this.error = 'Unable to load catalog right now.';
            }
            this.loading = false;
        },
        destroy() {
            clearInterval(this.heroTimer);
        },
        get hero() {
            return this.spotlight[this.activeSlide] || null;
        },
        updateHeroSrc() {
            const item = this.hero;
            if (!item || !item.trailer_key) {
                this.heroSrc = '';
                return;
            }
            const k = encodeURIComponent(item.trailer_key);
            const muteFlag = this.heroMuted ? '1' : '0';
            this.heroSrc = 'https://www.youtube.com/embed/' + k +
                '?autoplay=1&mute=' + muteFlag + '&controls=0&playsinline=1&rel=0&modestbranding=1&iv_load_policy=3&loop=1&playlist=' + k + '&enablejsapi=1';
        },
        startHeroRotation() {
            clearInterval(this.heroTimer);
            if (this.spotlight.length <= 1) return;
            this.heroTimer = setInterval(() => {
                if (this.activeVideo || document.hidden) return;
                this.activeSlide = (this.activeSlide + 1) % this.spotlight.length;
                this.slideEpoch++;
                this.updateHeroSrc();
            }, 30000);
        },
        setSlide(idx) {
            if (idx < 0 || idx >= this.spotlight.length) return;
            this.activeSlide = idx;
            this.slideEpoch++;
            this.updateHeroSrc();
            this.startHeroRotation();
        },
        prevSlide() {
            const n = this.spotlight.length;
            if (n <= 1) return;
            this.setSlide((this.activeSlide - 1 + n) % n);
        },
        nextSlide() {
            const n = this.spotlight.length;
            if (n <= 1) return;
            this.setSlide((this.activeSlide + 1) % n);
        },
        onHeroTouchStart(e) {
            const t = e.touches && e.touches[0];
            if (!t) return;
            this.touchStartX = t.clientX;
            this.touchStartY = t.clientY;
        },
        onHeroTouchEnd(e) {
            const t = e.changedTouches && e.changedTouches[0];
            if (!t || this.spotlight.length <= 1) return;
            const dx = t.clientX - this.touchStartX;
            const dy = t.clientY - this.touchStartY;
            if (Math.abs(dx) < 45 || Math.abs(dx) < Math.abs(dy)) return;
            if (dx < 0) this.nextSlide();
            else this.prevSlide();
        },
        toggleHeroMute() {
            this.heroMuted = !this.heroMuted;
            try { localStorage.setItem('orbit_hero_muted', this.heroMuted ? '1' : '0'); } catch (_) {}
            const iframe = this.$refs.heroIframe;
            if (!iframe || !iframe.contentWindow) return;
            const cmd = this.heroMuted ? 'mute' : 'unMute';
            iframe.contentWindow.postMessage(JSON.stringify({ event: 'command', func: cmd, args: [] }), '*');
        },
        stillURL(item) {
            if (item.backdrop_path) return 'https://image.tmdb.org/t/p/w780' + item.backdrop_path;
            if (item.poster_path) return 'https://image.tmdb.org/t/p/w500' + item.poster_path;
            return '/static/favicon.svg';
        },
        heroURL(item) {
            if (!item || !item.backdrop_path) return '';
            return 'https://image.tmdb.org/t/p/w1280' + item.backdrop_path;
        },
        directorImage(d) {
            if (d.backdrop_path) return 'https://image.tmdb.org/t/p/w780' + d.backdrop_path;
            if (d.profile_path) return 'https://image.tmdb.org/t/p/w500' + d.profile_path;
            return '/static/favicon.svg';
        },
        itemHref(item, fallbackType) {
            const t = item.media_type || fallbackType || 'movie';
            return (t === 'tv' ? '/tv/' : '/movie/') + item.id;
        },
        itemTitle(item) {
            return item.title || item.name || '';
        },
        itemYear(item) {
            const d = item.release_date || item.first_air_date || '';
            return d ? d.substring(0, 4) : '';
        },
        scrollRail(btn, dir) {
            const track = btn.closest('.rail-wrap')?.querySelector('.rail-track');
            if (!track) return;
            track.scrollBy({ left: dir * Math.max(track.clientWidth * 0.82, 320), behavior: 'smooth' });
        }
    };
}

function browsePage(initialSlug) {
    return {
        slug: initialSlug || 'now-playing',
        title: '',
        mediaType: 'movie',
        items: [],
        page: 1,
        totalPages: 1,
        loading: true,
        error: '',
        async init() {
            await this.load(1);
        },
        async switchShelf(newSlug) {
            if (this.slug === newSlug) return;
            this.slug = newSlug;
            window.history.replaceState({}, '', '/browse/' + newSlug);
            await this.load(1);
        },
        async load(p) {
            this.loading = true;
            this.error = '';
            try {
                const resp = await fetch('/api/catalog/shelf/' + encodeURIComponent(this.slug) + '?page=' + p);
                const data = await resp.json();
                if (!resp.ok) {
                    this.error = data.error || 'Failed to load shelf';
                    this.items = [];
                } else {
                    this.title = data.title || '';
                    this.mediaType = data.media_type || 'movie';
                    this.items = data.items || [];
                    this.page = data.page || 1;
                    this.totalPages = Math.min(data.total_pages || 1, 20);
                }
            } catch (_) {
                this.error = 'Failed to connect to server';
                this.items = [];
            }
            this.loading = false;
            window.scrollTo({ top: 0, behavior: 'smooth' });
        },
        stillURL(item) {
            if (item.backdrop_path) return 'https://image.tmdb.org/t/p/w780' + item.backdrop_path;
            if (item.poster_path) return 'https://image.tmdb.org/t/p/w500' + item.poster_path;
            return '/static/favicon.svg';
        },
        itemHref(item) {
            return (this.mediaType === 'tv' ? '/tv/' : '/movie/') + item.id;
        },
        itemTitle(item) { return item.title || item.name || ''; },
        itemYear(item) { return (item.release_date || item.first_air_date || '').substring(0, 4); }
    };
}

function searchResultsPage(initialQuery) {
    const allowedFilters = ['all', 'movie', 'tv', 'actor', 'director', 'person'];
    return {
        query: initialQuery || '',
        filter: 'all',
        results: [],
        filtered: [],
        loading: true,
        error: '',
        page: 1,
        totalPages: 1,
        started: false,
        async init() {
            if (this.started) return;
            this.started = true;
            const params = new URLSearchParams(window.location.search);
            if (this.$el && this.$el.dataset && this.$el.dataset.query) {
                this.query = this.$el.dataset.query;
            }
            const t = (params.get('type') || '').toLowerCase();
            if (allowedFilters.includes(t)) this.filter = t;
            if (this.query) await this.search(1);
            else this.loading = false;
        },
        apiType() {
            if (this.filter === 'actor' || this.filter === 'director' || this.filter === 'person') return 'person';
            return this.filter;
        },
        async search(p) {
            this.loading = true;
            this.error = '';
            try {
                const resp = await fetch('/api/search?q=' + encodeURIComponent(this.query) + '&page=' + p + '&type=' + this.apiType());
                const data = await resp.json();
                if (!resp.ok) {
                    this.error = data.error || 'Search failed';
                    this.results = [];
                } else {
                    this.results = (data.results || []).filter(r => r.media_type === 'movie' || r.media_type === 'tv' || r.media_type === 'person');
                    this.page = data.page || 1;
                    this.totalPages = data.total_pages || 1;
                }
                this.applyFilter();
            } catch (_) {
                this.error = 'Failed to connect to server';
                this.results = [];
                this.filtered = [];
            }
            this.loading = false;
        },
        setFilter(f) {
            if (this.filter === f) return;
            const prevApi = this.apiType();
            this.filter = f;
            this.updateURL();
            if (prevApi !== this.apiType()) this.search(this.page);
            else this.applyFilter();
        },
        updateURL() {
            const params = new URLSearchParams(window.location.search);
            params.set('q', this.query);
            params.set('type', this.filter);
            window.history.replaceState({}, '', '/search?' + params.toString());
        },
        applyFilter() {
            const f = this.filter;
            if (f === 'movie' || f === 'tv') this.filtered = this.results.filter(r => r.media_type === f);
            else if (f === 'actor') this.filtered = this.results.filter(r => r.media_type === 'person' && this.hasDepartment(r, 'acting'));
            else if (f === 'director') this.filtered = this.results.filter(r => r.media_type === 'person' && this.hasDepartment(r, 'directing'));
            else if (f === 'person') this.filtered = this.results.filter(r => r.media_type === 'person');
            else this.filtered = this.results;
        },
        hasDepartment(item, dept) {
            return (item.known_for_department || '').toLowerCase().indexOf(dept) !== -1;
        },
        get filteredMedia() {
            return this.filtered.filter(r => r.media_type === 'movie' || r.media_type === 'tv');
        },
        get filteredPeople() {
            return this.filtered.filter(r => r.media_type === 'person');
        },
        emptyMessage() {
            if (this.filter === 'actor') {
                return this.results.some(r => r.media_type === 'person')
                    ? 'No actors on this page. Try another page or filter.'
                    : 'No actors found.';
            }
            if (this.filter === 'director') {
                return this.results.some(r => r.media_type === 'person')
                    ? 'No directors on this page. Try another page or filter.'
                    : 'No directors found.';
            }
            return 'No results.';
        },
        itemHref(item) {
            if (item.media_type === 'person') return '/person/' + item.id;
            return (item.media_type === 'tv' ? '/tv/' : '/movie/') + item.id;
        },
        stillURL(item) {
            if (item.backdrop_path) return 'https://image.tmdb.org/t/p/w780' + item.backdrop_path;
            if (item.poster_path) return 'https://image.tmdb.org/t/p/w500' + item.poster_path;
            return '/static/favicon.svg';
        },
        personThumb(item) {
            return item.profile_path ? 'https://image.tmdb.org/t/p/w500' + item.profile_path : '/static/favicon.svg';
        },
        personRoleLabel(item) {
            const dept = item.known_for_department || '';
            const lower = dept.toLowerCase();
            if (lower.indexOf('acting') !== -1) return 'Actor';
            if (lower.indexOf('directing') !== -1) return 'Director';
            return dept || 'Artist';
        },
        personKnownFor(item) {
            const titles = (item.known_for || []).map(k => k.title || k.name).filter(Boolean).slice(0, 2);
            if (titles.length) return 'Known for: ' + titles.join(', ');
            return this.personRoleLabel(item);
        }
    };
}

function personFilmography(personId) {
    return {
        personId: personId,
        department: '',
        loading: true,
        error: '',
        acting: [],
        directing: [],
        crew: [],
        roleTab: 'acting',
        mediaFilter: 'all',
        sortBy: 'popular',
        started: false,
        async init() {
            if (this.started) return;
            this.started = true;
            this.department = (this.$el && this.$el.dataset && this.$el.dataset.department) || '';
            try {
                const resp = await fetch('/api/person/' + this.personId);
                const data = await resp.json();
                if (!resp.ok) {
                    this.error = data.error || 'Failed to load filmography';
                } else {
                    this.acting = data.acting || [];
                    this.directing = data.directing || [];
                    this.crew = data.crew || [];
                    this.roleTab = this.defaultTab();
                    if (this.isActor) {
                        this.mediaFilter = this.mediaCount('movie') > 0 ? 'movie' : 'tv';
                    }
                }
            } catch (_) {
                this.error = 'Failed to connect to server';
            }
            this.loading = false;
        },
        get isActor() {
            return (this.department || '').toLowerCase().indexOf('act') !== -1 && this.acting.length > 0;
        },
        defaultTab() {
            if (this.isActor) return 'acting';
            const dept = (this.department || '').toLowerCase();
            if (dept.indexOf('direct') !== -1 && this.directing.length) return 'directing';
            if (dept.indexOf('act') !== -1 && this.acting.length) return 'acting';
            for (const tab of ['acting', 'directing', 'crew']) {
                if (this[tab].length) return tab;
            }
            return 'acting';
        },
        tabCount(tab) {
            return (this[tab] || []).length;
        },
        mediaCount(type) {
            const list = this[this.roleTab] || [];
            return list.filter(c => c.media_type === type).length;
        },
        get filteredCredits() {
            const list = (this[this.roleTab] || []).slice();
            const media = this.mediaFilter;
            const out = list.filter(c => media === 'all' || c.media_type === media);
            const dateOf = c => c.release_date || '';
            const byDate = (a, b, dir) => {
                const da = dateOf(a);
                const db = dateOf(b);
                if (!da && !db) return 0;
                if (!da) return 1;
                if (!db) return -1;
                return dir * da.localeCompare(db);
            };
            if (this.sortBy === 'newest') out.sort((a, b) => byDate(a, b, -1));
            else if (this.sortBy === 'oldest') out.sort((a, b) => byDate(a, b, 1));
            else if (this.sortBy === 'rating') out.sort((a, b) => ((b.vote_average || 0) - (a.vote_average || 0)) || ((b.vote_count || 0) - (a.vote_count || 0)));
            else out.sort((a, b) => (b.popularity || 0) - (a.popularity || 0));
            return out;
        },
        stillURL(item) {
            if (item.backdrop_path) return 'https://image.tmdb.org/t/p/w780' + item.backdrop_path;
            if (item.poster_path) return 'https://image.tmdb.org/t/p/w500' + item.poster_path;
            return '/static/favicon.svg';
        },
        itemHref(item) {
            return (item.media_type === 'tv' ? '/tv/' : '/movie/') + item.id;
        },
        creditYear(item) {
            return (item.release_date || '').substring(0, 4);
        },
        creditSub(item) {
            const year = this.creditYear(item);
            const kind = item.media_type === 'tv' ? 'Series' : 'Film';
            return year ? year + ' · ' + kind : kind;
        },
        roleLabel(item) {
            let label = '';
            if (this.roleTab === 'acting') label = item.character || 'Actor';
            else label = item.job || item.department || '';
            if (item.media_type === 'tv' && item.episode_count > 0) {
                label = label ? label + ' · ' + item.episode_count + ' eps' : item.episode_count + ' eps';
            }
            return label;
        }
    };
}

function reviewSection(apiUrl) {
    return {
        reviews: [],
        page: 1,
        totalPages: 1,
        loading: true,
        async init() {
            await this.loadReviews();
        },
        async loadReviews() {
            this.loading = true;
            try {
                const resp = await fetch(apiUrl + '?page=' + this.page);
                if (resp.ok) {
                    const data = await resp.json();
                    this.reviews = (data.results || []).map(r => ({
                        ...r,
                        content: (r.content || '').replace(/<[^>]*>/g, ' ').replace(/\s+/g, ' ').trim()
                    }));
                    this.totalPages = data.total_pages || 1;
                }
            } catch (_) {}
            this.loading = false;
        }
    };
}

// YouTube-style hover-to-preview on any .still-card[data-preview-type][data-preview-id]
(function initCardHoverPreviews() {
    const HOVER_DELAY_MS = 450;
    const STORAGE_KEY = 'orbit_preview_muted';
    const previewCache = new Map();
    let previewMuted = true;
    try { previewMuted = localStorage.getItem(STORAGE_KEY) !== '0'; } catch (_) {}
    let activeCard = null;
    let activeIframe = null;
    let activeMuteBtn = null;
    let activePlaying = false;
    let hoverTimer = null;
    let handshakeTimer = null;
    let revealTimer = null;
    let autoplayGuardTimer = null;

    const ICON_MUTED = '<svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" aria-hidden="true"><polygon points="11 5 6 9 2 9 2 15 6 15 11 19 11 5"/><line x1="23" y1="9" x2="17" y2="15"/><line x1="17" y1="9" x2="23" y2="15"/></svg>';
    const ICON_SOUND = '<svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" aria-hidden="true"><polygon points="11 5 6 9 2 9 2 15 6 15 11 19 11 5"/><path d="M15.54 8.46a5 5 0 0 1 0 7.07"/><path d="M19.07 4.93a10 10 0 0 1 0 14.14"/></svg>';

    function canHoverPreview() {
        if (window.matchMedia('(prefers-reduced-motion: reduce)').matches) return false;
        return window.matchMedia('(hover: hover) and (pointer: fine)').matches;
    }

    function sendYTCommand(iframe, func) {
        if (!iframe || !iframe.contentWindow) return;
        iframe.contentWindow.postMessage(JSON.stringify({ event: 'command', func, args: [] }), '*');
    }

    function clearPreview() {
        clearTimeout(hoverTimer);
        clearInterval(handshakeTimer);
        clearTimeout(revealTimer);
        clearTimeout(autoplayGuardTimer);
        hoverTimer = null;
        handshakeTimer = null;
        revealTimer = null;
        autoplayGuardTimer = null;
        activeIframe = null;
        activeMuteBtn = null;
        activePlaying = false;
        if (!activeCard) return;
        const frame = activeCard.querySelector('.still-frame');
        if (frame) {
            frame.classList.remove('is-previewing', 'is-ready');
            const iframe = frame.querySelector('.still-preview-iframe');
            if (iframe) iframe.remove();
            const badge = frame.querySelector('.still-preview-badge');
            if (badge) badge.remove();
            const muteBtn = frame.querySelector('.still-preview-mute');
            if (muteBtn) muteBtn.remove();
        }
        activeCard = null;
    }

    async function fetchPreviewKey(type, id) {
        const cacheKey = type + ':' + id;
        if (previewCache.has(cacheKey)) return previewCache.get(cacheKey);
        try {
            const resp = await fetch('/api/preview/' + encodeURIComponent(type) + '/' + encodeURIComponent(id));
            if (!resp.ok) {
                previewCache.set(cacheKey, '');
                return '';
            }
            const data = await resp.json();
            const key = data.key || '';
            previewCache.set(cacheKey, key);
            return key;
        } catch (_) {
            return '';
        }
    }

    function updateMuteBtn(btn, muted) {
        if (!btn) return;
        btn.dataset.muted = muted ? '1' : '0';
        btn.innerHTML = muted ? ICON_MUTED : ICON_SOUND;
        btn.setAttribute('aria-label', muted ? 'Unmute preview' : 'Mute preview');
        btn.title = muted ? 'Unmute preview' : 'Mute preview';
    }

    window.addEventListener('message', (e) => {
        if (!activeIframe || e.source !== activeIframe.contentWindow) return;
        if (typeof e.data !== 'string') return;
        let msg;
        try { msg = JSON.parse(e.data); } catch (_) { return; }

        clearInterval(handshakeTimer);
        handshakeTimer = null;

        let state = null;
        if (msg.event === 'onStateChange' && typeof msg.info === 'number') {
            state = msg.info;
        } else if (msg.event === 'infoDelivery' && msg.info && typeof msg.info.playerState === 'number') {
            state = msg.info.playerState;
        }
        if (state === null) return;

        const frame = activeCard?.querySelector('.still-frame');
        if (!frame) return;

        if (state === 1) {
            activePlaying = true;
            clearTimeout(autoplayGuardTimer);
            autoplayGuardTimer = null;
            if (!frame.classList.contains('is-ready') && !revealTimer) {
                const cardRef = activeCard;
                revealTimer = setTimeout(() => {
                    revealTimer = null;
                    if (activeCard === cardRef && activePlaying) {
                        frame.classList.add('is-ready');
                    }
                }, 250);
            }
        } else if (state === 0 || state === 2) {
            // Hide immediately on end/pause so YouTube's overlay/related-videos UI never appears.
            activePlaying = false;
            clearTimeout(revealTimer);
            revealTimer = null;
            frame.classList.remove('is-ready');
        }
    });

    function mountPreview(card, key) {
        if (activeCard !== card || !key) return;
        const frame = card.querySelector('.still-frame');
        if (!frame) return;

        const iframe = document.createElement('iframe');
        iframe.className = 'still-preview-iframe';
        iframe.title = 'Trailer preview';
        iframe.tabIndex = -1;
        iframe.setAttribute('aria-hidden', 'true');
        iframe.allow = 'autoplay; encrypted-media';
        const k = encodeURIComponent(key);
        const muteFlag = previewMuted ? '1' : '0';
        const origin = encodeURIComponent(window.location.origin);
        iframe.src = 'https://www.youtube.com/embed/' + k +
            '?autoplay=1&mute=' + muteFlag +
            '&controls=0&disablekb=1&fs=0&playsinline=1&rel=0&modestbranding=1&iv_load_policy=3&start=10&loop=1&playlist=' +
            k + '&enablejsapi=1&origin=' + origin;

        iframe.addEventListener('load', () => {
            if (activeCard !== card) return;
            const ping = () => {
                if (!iframe.contentWindow || activeCard !== card) return;
                iframe.contentWindow.postMessage(JSON.stringify({ event: 'listening' }), '*');
            };
            ping();
            handshakeTimer = setInterval(ping, 250);

            // If browser autoplay policy blocks unmuted playback before user gesture,
            // fall back to muted playback so the preview still plays without showing YT's play button.
            if (!previewMuted) {
                autoplayGuardTimer = setTimeout(() => {
                    if (activeCard === card && !activePlaying) {
                        sendYTCommand(iframe, 'mute');
                        sendYTCommand(iframe, 'playVideo');
                        updateMuteBtn(activeMuteBtn, true);
                    }
                }, 1400);
            }
        });

        const badge = document.createElement('span');
        badge.className = 'still-preview-badge';
        badge.textContent = 'Preview';

        const muteBtn = document.createElement('button');
        muteBtn.type = 'button';
        muteBtn.className = 'still-preview-mute';
        updateMuteBtn(muteBtn, previewMuted);
        muteBtn.addEventListener('click', (e) => {
            e.preventDefault();
            e.stopPropagation();
            const currentlyMuted = muteBtn.dataset.muted === '1';
            previewMuted = !currentlyMuted;
            try { localStorage.setItem(STORAGE_KEY, previewMuted ? '1' : '0'); } catch (_) {}
            updateMuteBtn(muteBtn, previewMuted);
            sendYTCommand(iframe, previewMuted ? 'mute' : 'unMute');
        });

        activeIframe = iframe;
        activeMuteBtn = muteBtn;
        activePlaying = false;

        frame.appendChild(iframe);
        frame.appendChild(badge);
        frame.appendChild(muteBtn);
        frame.classList.add('is-previewing');
    }

    document.addEventListener('pointerover', (e) => {
        if (!canHoverPreview()) return;
        const card = e.target.closest?.('.still-card[data-preview-type][data-preview-id]');
        if (!card || card === activeCard) return;

        clearPreview();
        activeCard = card;
        const type = card.dataset.previewType;
        const id = card.dataset.previewId;

        hoverTimer = setTimeout(async () => {
            if (activeCard !== card) return;
            const key = await fetchPreviewKey(type, id);
            mountPreview(card, key);
        }, HOVER_DELAY_MS);
    });

    document.addEventListener('pointerout', (e) => {
        if (!activeCard) return;
        if (e.relatedTarget && activeCard.contains(e.relatedTarget)) return;
        clearPreview();
    });

    window.addEventListener('scroll', clearPreview, { passive: true });
    document.addEventListener('visibilitychange', () => {
        if (document.hidden) clearPreview();
    });
})();

// Global Download / Magnet & Subtitles Modal
window.openOrbitDownloads = function (el) {
    if (!el) return;
    const url = el.dataset.downloadUrl || '';
    const subtitlesUrl = el.dataset.subtitlesUrl || '';
    const subtitlesName = el.dataset.subtitlesName || '';
    const title = el.dataset.downloadTitle || 'Download';
    if (!url) return;
    window.dispatchEvent(new CustomEvent('orbit-download', {
        detail: { url, subtitlesUrl, subtitlesName, title }
    }));
};

function downloadModal() {
    const subtitlesCache = new Map();
    return {
        isOpen: false,
        activeTab: 'magnets',
        loading: false,
        error: '',
        title: '',
        lastURL: '',
        subtitlesURL: '',
        subtitlesName: '',
        subtitles: [],
        subtitlesLoaded: false,
        subLoading: false,
        subError: '',
        subQuery: '',
        get filteredSubtitles() {
            const q = (this.subQuery || '').trim().toLowerCase();
            if (!q) return this.subtitles;
            return this.subtitles.filter(s => {
                const hay = [s.label, s.display, s.language, s.file_name].filter(Boolean).join(' ').toLowerCase();
                return hay.includes(q);
            });
        },
        subtitleDownloadURL(sub, fmt) {
            if (!sub || !sub.vtt_url) return '#';
            const baseName = [this.subtitlesName || this.title.replace(/\s*—\s*Download$/i, ''), sub.label]
                .filter(Boolean)
                .join(' ');
            const params = new URLSearchParams();
            params.set('format', fmt === 'srt' ? 'srt' : 'vtt');
            params.set('download', '1');
            if (baseName) params.set('name', baseName);
            const sep = sub.vtt_url.includes('?') ? '&' : '?';
            return sub.vtt_url + sep + params.toString();
        },
        async open(detail) {
            const url = detail?.url || '';
            if (!url) return;
            const nextSubURL = detail.subtitlesUrl || '';
            this.title = detail.title || 'Download';
            this.subtitlesName = detail.subtitlesName || '';
            this.activeTab = 'magnets';
            this.subQuery = '';
            this.isOpen = true;
            this.error = '';

            if (this.subtitlesURL !== nextSubURL) {
                this.subtitlesURL = nextSubURL;
                this.subtitles = [];
                this.subtitlesLoaded = false;
                this.subError = '';
                this.subLoading = false;
            }

            const target = document.getElementById('download-modal-body');
            if (!target) return;

            if (this.lastURL === url && target.innerHTML.trim() !== '') {
                this.loading = false;
                return;
            }

            this.loading = true;
            target.innerHTML = '';
            try {
                if (window.htmx && typeof window.htmx.ajax === 'function') {
                    await window.htmx.ajax('GET', url, { target: '#download-modal-body', swap: 'innerHTML' });
                } else {
                    const resp = await fetch(url);
                    if (!resp.ok) throw new Error('HTTP ' + resp.status);
                    target.innerHTML = await resp.text();
                }
                this.lastURL = url;
            } catch (_) {
                this.error = 'Failed to load.';
            }
            this.loading = false;
        },
        async switchToSubtitles() {
            this.activeTab = 'subtitles';
            if (!this.subtitlesURL || this.subtitlesLoaded || this.subLoading) return;

            if (subtitlesCache.has(this.subtitlesURL)) {
                this.subtitles = subtitlesCache.get(this.subtitlesURL);
                this.subtitlesLoaded = true;
                return;
            }

            this.subLoading = true;
            this.subError = '';
            try {
                const resp = await fetch(this.subtitlesURL);
                const data = await resp.json();
                if (!resp.ok) {
                    this.subError = data.error || 'Failed to load.';
                } else if (data.enabled === false) {
                    this.subError = 'Unavailable.';
                } else {
                    const list = Array.isArray(data.subtitles) ? data.subtitles : [];
                    this.subtitles = list;
                    this.subtitlesLoaded = true;
                    subtitlesCache.set(this.subtitlesURL, list);
                }
            } catch (_) {
                this.subError = 'Failed to load.';
            }
            this.subLoading = false;
        },
        close() {
            this.isOpen = false;
        }
    };
}
