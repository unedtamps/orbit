/* Orbit — Criterion-inspired landing page controller (Alpine.js) */

function landingPage() {
    return {
        _inited: false,
        _heroTimer: null,
        _heroDuration: 7500,
        _observer: null,

        loading: true,
        error: '',
        blankPixel: 'data:image/gif;base64,R0lGODlhAQABAAD/ACwAAAAAAQABAAACADs=',

        heroSlides: [],
        activeHero: 0,
        heroPaused: false,

        spines: [],
        topFilm: null,
        directors: [],
        programs: [],

        async init() {
            if (this._inited) return;
            this._inited = true;

            this.setupReveal();

            try {
                const resp = await fetch('/api/catalog/home');
                let data = {};
                try {
                    data = await resp.json();
                } catch (_) {
                    data = {};
                }

                if (!resp.ok) {
                    this.error = (data && data.error) || 'Unavailable.';
                    this.loading = false;
                    return;
                }

                this.build(data || {});
                this.startHeroTimer();
            } catch (_) {
                this.error = 'Unavailable.';
            }

            this.loading = false;
        },

        setupReveal() {
            if (typeof window === 'undefined') return;
            const els = document.querySelectorAll('[data-reveal]');
            if (!els.length) return;
            if (!('IntersectionObserver' in window)) {
                els.forEach(el => el.classList.add('is-visible'));
                return;
            }
            this._observer = new IntersectionObserver(entries => {
                entries.forEach(entry => {
                    if (entry.isIntersecting) {
                        entry.target.classList.add('is-visible');
                        this._observer.unobserve(entry.target);
                    }
                });
            }, { threshold: 0.05, rootMargin: '0px 0px -24px 0px' });
            els.forEach(el => this._observer.observe(el));
        },

        build(data) {
            const spotlight = Array.isArray(data.spotlight) ? data.spotlight : [];
            const shelves = Array.isArray(data.shelves) ? data.shelves : [];
            const directors = Array.isArray(data.directors) ? data.directors : [];

            const bySlug = {};
            shelves.forEach(s => {
                if (s && s.slug) bySlug[s.slug] = s;
            });

            // Band I — Hero spotlight (up to 4 unique backdrop stills)
            const heroSeen = new Set();
            const heroSlides = [];
            spotlight.forEach(s => {
                if (!s || !s.id || !s.backdrop_path) return;
                const key = (s.media_type || 'movie') + '-' + s.id;
                if (heroSeen.has(key)) return;
                heroSeen.add(key);
                heroSlides.push(s);
            });
            this.heroSlides = heroSlides.slice(0, 4);
            this.activeHero = 0;

            // Band II — Archival Poster Wall (up to 12 deduplicated 2:3 posters)
            const spineSeen = new Set();
            const spines = [];
            const pushSpine = (item, fallbackType) => {
                if (!item || !item.id || !item.poster_path) return;
                const type = item.media_type || fallbackType || 'movie';
                const key = type + '-' + item.id;
                if (spineSeen.has(key)) return;
                spineSeen.add(key);
                spines.push(Object.assign({}, item, {
                    media_type: type,
                    title: item.title || item.name || ''
                }));
            };
            ['critically-acclaimed', 'world-cinema', 'now-playing'].forEach(slug => {
                const shelf = bySlug[slug];
                if (!shelf || !Array.isArray(shelf.items)) return;
                shelf.items.forEach(it => pushSpine(it, shelf.media_type));
            });
            this.spines = spines.slice(0, 12);

            // Band III — Highest-rated feature film + 6 directors
            const acclaimed = bySlug['critically-acclaimed'];
            if (acclaimed && Array.isArray(acclaimed.items) && acclaimed.items.length) {
                const sorted = acclaimed.items.slice().sort((a, b) =>
                    ((b && b.vote_average) || 0) - ((a && a.vote_average) || 0)
                );
                const pick = sorted.find(it => it && it.backdrop_path) || sorted[0];
                if (pick) {
                    this.topFilm = Object.assign({}, pick, {
                        media_type: pick.media_type || acclaimed.media_type || 'movie',
                        title: pick.title || pick.name || ''
                    });
                }
            }
            if (!this.topFilm && this.heroSlides.length) {
                this.topFilm = this.heroSlides[0];
            }

            this.directors = directors
                .filter(d => d && d.id && d.name)
                .slice(0, 6);

            // Band IV — Four curated programs, each led by its highest-rated title
            const programSlugs = [
                'critically-acclaimed',
                'now-playing',
                'world-cinema',
                'acclaimed-tv'
            ];
            const usedStills = new Set();
            const programs = [];
            programSlugs.forEach(slug => {
                const shelf = bySlug[slug];
                if (!shelf || !Array.isArray(shelf.items) || shelf.items.length === 0) return;

                const ranked = shelf.items.slice().sort((a, b) =>
                    ((b && b.vote_average) || 0) - ((a && a.vote_average) || 0)
                );
                // Prefer highest-rated unused backdrop so each card looks distinct
                const lead = ranked.find(it => it && it.backdrop_path && !usedStills.has(it.backdrop_path)) ||
                    ranked.find(it => it && it.backdrop_path) ||
                    ranked.find(it => it && it.poster_path) ||
                    ranked[0];
                if (!lead) return;
                if (lead.backdrop_path) usedStills.add(lead.backdrop_path);

                const isTV = shelf.media_type === 'tv';
                programs.push({
                    slug: slug,
                    title: shelf.title || slug,
                    leadTitle: lead.title || lead.name || '',
                    rating: lead.vote_average ? lead.vote_average.toFixed(1) : '',
                    year: this.itemYear(lead),
                    count: shelf.items.length,
                    label: isTV ? 'SERIES' : 'FILMS',
                    still: this.backdropURL(lead, 'w780'),
                    href: '/browse/' + encodeURIComponent(slug)
                });
            });
            this.programs = programs;
        },

        /* ── Hero auto-advance ──────────────────────────────────── */

        startHeroTimer() {
            clearInterval(this._heroTimer);
            if (this.heroSlides.length < 2) return;
            this._heroTimer = setInterval(() => {
                if (this.heroPaused || (typeof document !== 'undefined' && document.hidden)) return;
                this.activeHero = (this.activeHero + 1) % this.heroSlides.length;
            }, this._heroDuration);
        },

        setHero(idx) {
            const n = this.heroSlides.length;
            if (!n) return;
            this.activeHero = ((Number(idx) % n) + n) % n;
            this.startHeroTimer();
        },

        handleHeroKey(e) {
            if (!e || (e.key !== 'ArrowLeft' && e.key !== 'ArrowRight')) return;
            const el = e.target;
            if (el && (el.tagName === 'INPUT' || el.tagName === 'TEXTAREA' ||
                el.tagName === 'SELECT' || el.isContentEditable)) return;
            if (this.heroSlides.length < 2) return;
            e.preventDefault();
            this.setHero(this.activeHero + (e.key === 'ArrowRight' ? 1 : -1));
        },

        /* ── Computed ───────────────────────────────────────────── */

        get activeFilm() {
            return this.heroSlides[this.activeHero] || {
                id: null,
                media_type: 'movie',
                title: 'Orbit',
                release_date: '',
                vote_average: 0
            };
        },

        get marqueeSpines() {
            if (!this.spines.length) return [];
            return this.spines.concat(this.spines);
        },

        /* ── Helpers ────────────────────────────────────────────── */

        backdropURL(item, size) {
            if (!item) return '';
            if (item.backdrop_path) return 'https://image.tmdb.org/t/p/' + (size || 'w1280') + item.backdrop_path;
            if (item.poster_path) return 'https://image.tmdb.org/t/p/w500' + item.poster_path;
            return '';
        },

        posterURL(item) {
            if (!item) return this.blankPixel;
            if (item.poster_path) return 'https://image.tmdb.org/t/p/w342' + item.poster_path;
            if (item.backdrop_path) return 'https://image.tmdb.org/t/p/w500' + item.backdrop_path;
            return this.blankPixel;
        },

        directorURL(d) {
            if (!d) return '';
            if (d.backdrop_path) return 'https://image.tmdb.org/t/p/w780' + d.backdrop_path;
            if (d.profile_path) return 'https://image.tmdb.org/t/p/w500' + d.profile_path;
            return '';
        },

        programMeta(p) {
            if (!p) return '';
            return [p.leadTitle, p.year].filter(Boolean).join(' · ');
        },

        directorHref(d) {
            return d && d.id ? '/director/' + d.id : '/browse';
        },

        padNum(n, width) {
            const value = Number.isFinite(n) ? Math.max(0, Math.trunc(n)) : 0;
            return String(value).padStart(width || 2, '0');
        },

        itemYear(item) {
            if (!item) return '';
            const date = item.release_date || item.first_air_date || '';
            return date ? String(date).slice(0, 4) : '';
        },

        itemHref(item) {
            if (!item || !item.id) return '/catalog';
            return ((item.media_type || 'movie') === 'tv' ? '/tv/' : '/movie/') + item.id;
        }
    };
}
