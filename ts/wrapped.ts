// GitLens Wrapped — story-style year-in-review deck.
// Everything dynamic is rendered with DOM APIs (textContent / createElement),
// never raw innerHTML, so repo names and dates are treated as plain text.

interface BackfillInfo {
    status: 'pending' | 'running' | 'done' | 'error';
    pending: number;
    running: number;
    done: number;
    error: number;
}

interface DayStat {
    date: string;
    count: number;
}

interface RepoStat {
    repo_id: number;
    full_name: string;
    commits: number;
}

interface YearStatsResponse {
    year: number;
    total_commits: number;
    active_days: number;
    most_active_day: DayStat | null;
    longest_streak: number;
    current_streak: number;
    busiest_weekday: string;
    monthly_totals: number[];
    daily_counts: Record<string, number>;
    top_repos: RepoStat[];
    repo_id?: number;
    repo_name?: string;
    backfill?: BackfillInfo;
}

type RecapPart = string | { text: string; strong?: boolean };

const SLIDE_TOTAL = 8;
const MAX_BACKFILL_POLLS = 24;
const BACKFILL_POLL_INTERVAL_MS = 5000;
const SLIDE_LABELS = [
    'Your year in code',
    'Total commits',
    'Consistency',
    'Peak day',
    'Month by month',
    'Top repositories',
    'Contribution heatmap',
    "That's a wrap",
];

const MONTH_NAMES = [
    'January', 'February', 'March', 'April', 'May', 'June',
    'July', 'August', 'September', 'October', 'November', 'December',
];
const MONTH_SHORT = [
    'Jan', 'Feb', 'Mar', 'Apr', 'May', 'Jun',
    'Jul', 'Aug', 'Sep', 'Oct', 'Nov', 'Dec',
];

// ─── Small helpers ──────────────────────────────────────────────

function el<K extends keyof HTMLElementTagNameMap>(
    tag: K,
    className?: string,
    text?: string
): HTMLElementTagNameMap[K] {
    const node = document.createElement(tag);
    if (className) node.className = className;
    if (text !== undefined) node.textContent = text;
    return node;
}

function prefersReducedMotion(): boolean {
    try {
        return window.matchMedia('(prefers-reduced-motion: reduce)').matches;
    } catch {
        return false;
    }
}

function isLeapYear(year: number): boolean {
    return (year % 4 === 0 && year % 100 !== 0) || year % 400 === 0;
}

function formatNumber(n: number): string {
    return Math.max(0, Math.round(n)).toLocaleString();
}

function formatPerDay(value: number): string {
    if (!Number.isFinite(value) || value <= 0) return '0';
    if (value >= 10) return String(Math.round(value));
    return value.toFixed(1).replace(/\.0$/, '');
}

function parseIsoDate(date: string): Date | null {
    const match = /^(\d{4})-(\d{2})-(\d{2})$/.exec(date);
    if (!match) return null;
    const d = new Date(Date.UTC(Number(match[1]), Number(match[2]) - 1, Number(match[3])));
    return Number.isNaN(d.getTime()) ? null : d;
}

function formatFriendlyDate(date: string): string {
    const d = parseIsoDate(date);
    if (!d) return date;
    try {
        return new Intl.DateTimeFormat(undefined, {
            weekday: 'long',
            month: 'long',
            day: 'numeric',
            year: 'numeric',
            timeZone: 'UTC',
        }).format(d);
    } catch {
        return date;
    }
}

function formatShortDate(date: string): string {
    const d = parseIsoDate(date);
    if (!d) return date;
    try {
        return new Intl.DateTimeFormat(undefined, {
            month: 'short',
            day: 'numeric',
            year: 'numeric',
            timeZone: 'UTC',
        }).format(d);
    } catch {
        return date;
    }
}

function normalizeStats(raw: YearStatsResponse, yearParam: string): YearStatsResponse {
    const parsedYear = parseInt(yearParam, 10);
    const monthly = Array.isArray(raw.monthly_totals) ? raw.monthly_totals.slice(0, 12) : [];
    while (monthly.length < 12) monthly.push(0);

    const topRepos = Array.isArray(raw.top_repos)
        ? raw.top_repos
            .filter((repo): repo is RepoStat =>
                !!repo && typeof repo.full_name === 'string' && typeof repo.commits === 'number'
            )
            .slice()
            .sort((a, b) => b.commits - a.commits)
        : [];

    const day = raw.most_active_day;
    const mostActiveDay: DayStat | null =
        day && typeof day.date === 'string' && typeof day.count === 'number'
            ? { date: day.date, count: day.count }
            : null;

    return {
        ...raw,
        year: Number.isFinite(raw.year) ? raw.year : parsedYear,
        total_commits: Number(raw.total_commits) || 0,
        active_days: Number(raw.active_days) || 0,
        most_active_day: mostActiveDay,
        longest_streak: Number(raw.longest_streak) || 0,
        current_streak: Number(raw.current_streak) || 0,
        busiest_weekday: typeof raw.busiest_weekday === 'string' ? raw.busiest_weekday : '',
        monthly_totals: monthly.map((v) => Number(v) || 0),
        daily_counts: raw.daily_counts && typeof raw.daily_counts === 'object' ? raw.daily_counts : {},
        top_repos: topRepos,
    };
}

function appendParts(parent: HTMLElement, parts: RecapPart[]): void {
    for (const part of parts) {
        if (typeof part === 'string') {
            parent.appendChild(document.createTextNode(part));
        } else {
            const span = document.createElement(part.strong ? 'strong' : 'span');
            if (part.strong) span.className = 'wrapped-recap-em';
            span.textContent = part.text;
            parent.appendChild(span);
        }
    }
}

function recapParts(stats: YearStatsResponse, subject: 'you' | 'I'): RecapPart[] {
    const repoCount = stats.top_repos.length;
    const repoLabel = repoCount >= 10 ? '10+' : String(repoCount);
    const parts: RecapPart[] = [
        'In ',
        { text: String(stats.year), strong: true },
        `, ${subject} made `,
        { text: formatNumber(stats.total_commits), strong: true },
        stats.total_commits === 1 ? ' commit' : ' commits',
    ];
    if (repoCount > 0) {
        parts.push(
            ' across ',
            { text: repoLabel, strong: true },
            repoCount === 1 ? ' repository' : ' repositories'
        );
    }
    parts.push(
        ', showed up on ',
        { text: String(stats.active_days), strong: true },
        stats.active_days === 1 ? ' day' : ' days'
    );
    if (stats.longest_streak > 0) {
        parts.push(
            ', and built a ',
            { text: String(stats.longest_streak), strong: true },
            '-day streak'
        );
    }
    parts.push('.');
    return parts;
}

function recapPlainText(stats: YearStatsResponse, subject: 'you' | 'I'): string {
    return recapParts(stats, subject)
        .map((part) => (typeof part === 'string' ? part : part.text))
        .join('');
}

function createShareIcon(): SVGSVGElement {
    const ns = 'http://www.w3.org/2000/svg';
    const svg = document.createElementNS(ns, 'svg');
    svg.setAttribute('width', '18');
    svg.setAttribute('height', '18');
    svg.setAttribute('viewBox', '0 0 24 24');
    svg.setAttribute('fill', 'none');
    svg.setAttribute('stroke', 'currentColor');
    svg.setAttribute('stroke-width', '2');
    svg.setAttribute('stroke-linecap', 'round');
    svg.setAttribute('stroke-linejoin', 'round');
    svg.setAttribute('aria-hidden', 'true');

    const path = document.createElementNS(ns, 'path');
    path.setAttribute('d', 'M4 12v7a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2v-7');
    const polyline = document.createElementNS(ns, 'polyline');
    polyline.setAttribute('points', '16 6 12 2 8 6');
    const line = document.createElementNS(ns, 'line');
    line.setAttribute('x1', '12');
    line.setAttribute('y1', '2');
    line.setAttribute('x2', '12');
    line.setAttribute('y2', '15');

    svg.appendChild(path);
    svg.appendChild(polyline);
    svg.appendChild(line);
    return svg;
}

// ─── App bootstrap ──────────────────────────────────────────────

function initWrapped(): void {
    const root = document.querySelector<HTMLElement>('[data-wrapped-app]');
    if (!root) return;

    const deckRaw = document.getElementById('wrapped-deck') as HTMLDivElement | null;
    const stateRaw = document.getElementById('wrapped-state') as HTMLDivElement | null;
    const progressRaw = document.getElementById('wrapped-progress') as HTMLDivElement | null;
    const controlsRaw = document.getElementById('wrapped-controls') as HTMLElement | null;
    const prevRaw = document.getElementById('wrapped-prev') as HTMLButtonElement | null;
    const nextRaw = document.getElementById('wrapped-next') as HTMLButtonElement | null;
    const counterRaw = document.getElementById('wrapped-counter') as HTMLSpanElement | null;
    const topSelect = document.getElementById('wrapped-year') as HTMLSelectElement | null;
    const backfillPillRaw = document.getElementById('wrapped-backfill-pill') as HTMLDivElement | null;
    const backfillTextRaw = document.getElementById('wrapped-backfill-text') as HTMLSpanElement | null;

    if (
        !deckRaw || !stateRaw || !progressRaw || !controlsRaw ||
        !prevRaw || !nextRaw || !counterRaw || !backfillPillRaw || !backfillTextRaw
    ) {
        return;
    }

    // Narrowed aliases so nested helpers see non-null elements.
    const deck: HTMLDivElement = deckRaw;
    const state: HTMLDivElement = stateRaw;
    const progress: HTMLDivElement = progressRaw;
    const controls: HTMLElement = controlsRaw;
    const prevBtn: HTMLButtonElement = prevRaw;
    const nextBtn: HTMLButtonElement = nextRaw;
    const counter: HTMLSpanElement = counterRaw;
    const backfillPill: HTMLDivElement = backfillPillRaw;
    const backfillText: HTMLSpanElement = backfillTextRaw;

    const userLogin = (root.dataset.user || '').trim();

    // ── State ──
    let stats: YearStatsResponse | null = null;
    let slideCount = SLIDE_TOTAL;
    let currentSlide = 0;
    let selects: HTMLSelectElement[] = topSelect ? [topSelect] : [];
    let pendingFinaleSelect: HTMLSelectElement | null = null;
    let loadGeneration = 0;
    let abortController: AbortController | null = null;
    let backfillTimer: number | null = null;
    let backfillAttempts = 0;

    let navTarget: number | null = null;
    let navTimer: number | null = null;
    let scrollRafPending = false;
    let lastDeckWidth = 0;

    const queryYear = new URLSearchParams(window.location.search).get('year');
    const fallbackYear = root.dataset.year || String(new Date().getFullYear());
    let currentYear = queryYear && /^\d{4}$/.test(queryYear) ? queryYear : fallbackYear;

    // ── Slide building helpers ──

    function reveal(node: HTMLElement, index: number): HTMLElement {
        node.classList.add('wrapped-reveal');
        node.style.setProperty('--reveal-i', String(index));
        return node;
    }

    function createSlide(tone: string, build: (inner: HTMLDivElement) => void): HTMLElement {
        const slide = el('section', 'wrapped-slide');
        slide.dataset.tone = tone;
        const inner = el('div', 'wrapped-slide-inner');
        build(inner);
        slide.appendChild(inner);
        return slide;
    }

    function createStatCard(
        value: string,
        unit: string,
        label: string,
        hint?: string,
        wide = false
    ): HTMLElement {
        const card = el('div', 'wrapped-card wrapped-stat' + (wide ? ' wrapped-stat--wide' : ''));
        const valueNode = el('div', 'wrapped-stat-value');
        valueNode.appendChild(document.createTextNode(value));
        if (unit) valueNode.appendChild(el('span', 'wrapped-stat-unit', unit));
        card.appendChild(valueNode);
        card.appendChild(el('span', 'wrapped-stat-label', label));
        if (hint) card.appendChild(el('span', 'wrapped-stat-hint', hint));
        return card;
    }

    function createChip(value: string, label: string): HTMLElement {
        const chip = el('span', 'wrapped-chip');
        chip.appendChild(el('span', 'wrapped-chip-value', value));
        chip.appendChild(el('span', 'wrapped-chip-label', label));
        return chip;
    }

    function createFinaleYearSelect(): HTMLSelectElement {
        const select = el('select', 'wrapped-year-select');
        select.id = 'wrapped-year-finale';
        select.setAttribute('aria-label', 'Select year');
        if (topSelect) {
            for (const option of Array.from(topSelect.options)) {
                const clone = document.createElement('option');
                clone.value = option.value;
                clone.textContent = option.textContent;
                select.appendChild(clone);
            }
        } else {
            const option = document.createElement('option');
            option.value = currentYear;
            option.textContent = currentYear;
            select.appendChild(option);
        }
        select.value = currentYear;
        select.addEventListener('change', onYearSelectChange);
        pendingFinaleSelect = select;
        return select;
    }

    function buildCoverSlide(s: YearStatsResponse): HTMLElement {
        return createSlide('cover', (inner) => {
            inner.classList.add('wrapped-cover');

            inner.appendChild(reveal(el('p', 'wrapped-eyebrow', 'GitLens Wrapped'), 0));

            const mark = el('div', 'wrapped-cover-mark');
            const ringOne = el('span', 'wrapped-cover-ring wrapped-cover-ring--one');
            ringOne.setAttribute('aria-hidden', 'true');
            const ringTwo = el('span', 'wrapped-cover-ring wrapped-cover-ring--two');
            ringTwo.setAttribute('aria-hidden', 'true');
            const yearNode = el('div', 'wrapped-cover-year', String(s.year));
            mark.appendChild(ringOne);
            mark.appendChild(ringTwo);
            mark.appendChild(yearNode);
            inner.appendChild(reveal(mark, 1));

            inner.appendChild(reveal(el('h1', 'wrapped-cover-title', 'Your year in code'), 2));

            if (userLogin) {
                inner.appendChild(reveal(el('p', 'wrapped-cover-user', '@' + userLogin), 3));
            }

            const tea = el('p', 'wrapped-subtitle', `A look back at the commits, streaks, and days that made up your ${s.year}.`);
            inner.appendChild(reveal(tea, 3));

            const teaser = el('div', 'wrapped-cover-teaser');
            const repoCount = s.top_repos.length;
            const repoLabel = repoCount >= 10 ? '10+' : String(repoCount);
            teaser.appendChild(createChip(repoLabel, repoCount === 1 ? 'repo' : 'repos'));
            teaser.appendChild(createChip(String(s.active_days), s.active_days === 1 ? 'active day' : 'active days'));
            inner.appendChild(reveal(teaser, 4));

            inner.appendChild(reveal(el('p', 'wrapped-cover-gesture', 'Swipe or tap next to begin'), 5));
        });
    }

    function buildCommitsSlide(s: YearStatsResponse): HTMLElement {
        return createSlide('commits', (inner) => {
            inner.appendChild(reveal(el('p', 'wrapped-eyebrow', 'The headline'), 0));

            const hero = el('div', 'wrapped-commits-hero');
            const numberNode = el('span', 'wrapped-hero-number', '0');
            numberNode.dataset.countup = String(s.total_commits);
            numberNode.setAttribute('aria-label', formatNumber(s.total_commits) + ' commits');
            hero.appendChild(numberNode);
            hero.appendChild(el('span', 'wrapped-hero-unit', s.total_commits === 1 ? 'commit' : 'commits'));
            inner.appendChild(reveal(hero, 1));

            inner.appendChild(reveal(el('h2', 'wrapped-title', 'The year you shipped.'), 2));

            const perDay = s.active_days > 0 ? s.total_commits / s.active_days : 0;
            const perDayLabel = formatPerDay(perDay);
            const subtitle = s.active_days > 0
                ? `That's about ${perDayLabel} ${perDayLabel === '1' ? 'commit' : 'commits'} for every day you were active.`
                : 'Every commit counts.';
            inner.appendChild(reveal(el('p', 'wrapped-subtitle', subtitle), 3));
        });
    }

    function buildConsistencySlide(s: YearStatsResponse): HTMLElement {
        const daysInYear = isLeapYear(s.year) ? 366 : 365;
        return createSlide('consistency', (inner) => {
            inner.appendChild(reveal(el('p', 'wrapped-eyebrow', 'Consistency'), 0));
            inner.appendChild(reveal(el('h2', 'wrapped-title', 'You kept showing up.'), 1));
            inner.appendChild(reveal(
                el(
                    'p',
                    'wrapped-subtitle',
                    `Commits landed on ${s.active_days} of ${daysInYear} days in ${s.year}.`
                ),
                2
            ));

            const grid = el('div', 'wrapped-stats-grid');
            grid.appendChild(reveal(
                createStatCard(String(s.active_days), '', 'Active days', `Out of ${daysInYear} days in ${s.year}.`, true),
                3
            ));
            grid.appendChild(reveal(
                createStatCard(String(s.longest_streak), s.longest_streak === 1 ? 'day' : 'days', 'Longest streak'),
                4
            ));
            grid.appendChild(reveal(
                createStatCard(String(s.current_streak), s.current_streak === 1 ? 'day' : 'days', 'Current streak'),
                5
            ));
            inner.appendChild(grid);
        });
    }

    function buildPeakSlide(s: YearStatsResponse): HTMLElement {
        return createSlide('peak', (inner) => {
            inner.appendChild(reveal(el('p', 'wrapped-eyebrow', 'Peak day'), 0));
            inner.appendChild(reveal(el('h2', 'wrapped-title', 'Your biggest day.'), 1));

            const card = el('div', 'wrapped-card wrapped-peak-card');
            if (s.most_active_day) {
                card.appendChild(reveal(
                    el('p', 'wrapped-peak-date', formatFriendlyDate(s.most_active_day.date)),
                    2
                ));
                const countRow = el('div', 'wrapped-peak-count');
                countRow.appendChild(el('span', 'wrapped-peak-number', formatNumber(s.most_active_day.count)));
                countRow.appendChild(el(
                    'span',
                    'wrapped-peak-unit',
                    s.most_active_day.count === 1 ? 'commit in a single day' : 'commits in a single day'
                ));
                card.appendChild(reveal(countRow, 3));
            } else {
                card.appendChild(reveal(
                    el('p', 'wrapped-peak-empty', 'No single standout day — your commits were spread across the year.'),
                    2
                ));
            }
            inner.appendChild(card);

            if (s.busiest_weekday) {
                const weekdayCard = el('div', 'wrapped-card wrapped-peak-weekday');
                weekdayCard.appendChild(el('span', 'wrapped-stat-label', 'Busiest weekday'));
                weekdayCard.appendChild(el('span', 'wrapped-peak-weekday-name', s.busiest_weekday));
                inner.appendChild(reveal(weekdayCard, 4));
            }
        });
    }

    function buildMonthlySlide(s: YearStatsResponse): HTMLElement {
        const monthly = s.monthly_totals;
        const max = monthly.reduce((acc, value) => Math.max(acc, value), 0);
        const bestIndex = max > 0 ? monthly.indexOf(max) : -1;

        return createSlide('monthly', (inner) => {
            inner.appendChild(reveal(el('p', 'wrapped-eyebrow', 'Month by month'), 0));
            inner.appendChild(reveal(el('h2', 'wrapped-title', 'Your rhythm across the year.'), 1));

            const callout = el('p', 'wrapped-callout');
            if (bestIndex >= 0) {
                callout.appendChild(document.createTextNode('Best month: '));
                callout.appendChild(el(
                    'strong',
                    undefined,
                    `${MONTH_NAMES[bestIndex]} · ${formatNumber(max)} commits`
                ));
            } else {
                callout.textContent = 'A quiet year on the calendar.';
            }
            inner.appendChild(reveal(callout, 2));

            const card = el('div', 'wrapped-card wrapped-months-card');
            const months = el('div', 'wrapped-months');

            for (let i = 0; i < 12; i++) {
                const count = monthly[i] || 0;
                const isBest = i === bestIndex;
                const col = el('div', 'wrapped-month' + (isBest ? ' is-best' : ''));
                col.style.setProperty('--i', String(i));

                const track = el('div', 'wrapped-month-track');
                const bar = el('span', 'wrapped-month-bar');
                const pct = max > 0 ? (count / max) * 100 : 0;
                bar.style.height = (count > 0 ? Math.max(4, pct) : 0).toFixed(1) + '%';
                bar.style.setProperty('--i', String(i));

                const dayLabel = `${MONTH_NAMES[i]} ${s.year}: ${formatNumber(count)} ${count === 1 ? 'commit' : 'commits'}`;
                bar.setAttribute('role', 'img');
                bar.setAttribute('aria-label', dayLabel);
                bar.title = dayLabel;

                track.appendChild(bar);
                col.appendChild(track);
                col.appendChild(el('span', 'wrapped-month-label', MONTH_SHORT[i]));
                months.appendChild(col);
            }

            card.appendChild(months);
            inner.appendChild(reveal(card, 3));
        });
    }

    function buildReposSlide(s: YearStatsResponse): HTMLElement {
        const repos = s.top_repos;
        return createSlide('repos', (inner) => {
            inner.appendChild(reveal(el('p', 'wrapped-eyebrow', 'Where the work happened'), 0));
            inner.appendChild(reveal(el('h2', 'wrapped-title', 'Your top repositories.'), 1));

            if (repos.length === 0) {
                inner.appendChild(reveal(
                    el('p', 'wrapped-subtitle', `No repository activity was recorded for ${s.year}.`),
                    2
                ));
                return;
            }

            inner.appendChild(reveal(
                el('p', 'wrapped-subtitle', 'The repositories that carried your commits this year.'),
                2
            ));

            const card = el('div', 'wrapped-card');
            const list = el('div', 'wrapped-repo-list');
            const maxRepo = repos[0] ? repos[0].commits : 0;
            const total = s.total_commits;

            repos.forEach((repo, index) => {
                const row = el('div', 'wrapped-repo-row');
                row.appendChild(el('span', 'wrapped-repo-rank', String(index + 1).padStart(2, '0')));

                const body = el('div', 'wrapped-repo-body');
                const top = el('div', 'wrapped-repo-top');
                top.appendChild(el('span', 'wrapped-repo-name', repo.full_name));

                const value = el('span', 'wrapped-repo-value');
                value.appendChild(el('strong', undefined, formatNumber(repo.commits)));

                const sharePct = total > 0 ? (repo.commits / total) * 100 : 0;
                const shareLabel = sharePct > 0 && sharePct < 1 ? '<1' : String(Math.round(sharePct));
                value.appendChild(document.createTextNode(` · ${shareLabel}%`));
                top.appendChild(value);
                body.appendChild(top);

                const track = el('div', 'wrapped-repo-track');
                const fill = el('span', 'wrapped-repo-fill');
                const widthPct = maxRepo > 0 ? (repo.commits / maxRepo) * 100 : 0;
                fill.style.width = (widthPct > 0 ? Math.max(2, widthPct) : 0).toFixed(1) + '%';
                fill.style.setProperty('--i', String(index));
                track.appendChild(fill);
                body.appendChild(track);

                row.appendChild(body);
                list.appendChild(reveal(row, Math.min(6, index + 3)));
            });

            card.appendChild(list);
            inner.appendChild(card);
        });
    }

    function buildHeatmapCells(container: HTMLElement, dailyCounts: Record<string, number>, year: number): void {
        const startUtc = Date.UTC(year, 0, 1);
        const msPerDay = 86400000;
        const totalDays = isLeapYear(year) ? 366 : 365;
        const startDow = new Date(startUtc).getUTCDay();

        let max = 0;
        for (const value of Object.values(dailyCounts)) {
            if (value > max) max = value;
        }

        for (let i = 0; i < startDow; i++) {
            const blank = el('span', 'wrapped-heat-cell wrapped-heat-blank');
            blank.setAttribute('aria-hidden', 'true');
            container.appendChild(blank);
        }

        for (let i = 0; i < totalDays; i++) {
            const date = new Date(startUtc + i * msPerDay);
            const key = date.toISOString().slice(0, 10);
            const count = dailyCounts[key] || 0;
            const level = count <= 0 || max <= 0
                ? 0
                : Math.min(4, Math.ceil(Math.sqrt(count / max) * 4));
            const cell = el('span', `wrapped-heat-cell wrapped-heat-l${level}`);
            const label = `${formatShortDate(key)}: ${formatNumber(count)} ${count === 1 ? 'commit' : 'commits'}`;
            cell.title = label;
            cell.setAttribute('role', 'img');
            cell.setAttribute('aria-label', label);
            container.appendChild(cell);
        }
    }

    function buildHeatmapSlide(s: YearStatsResponse): HTMLElement {
        return createSlide('heatmap', (inner) => {
            inner.appendChild(reveal(el('p', 'wrapped-eyebrow', 'The year in pixels'), 0));
            inner.appendChild(reveal(el('h2', 'wrapped-title', 'Every day you committed.'), 1));
            inner.appendChild(reveal(
                el('p', 'wrapped-subtitle', `${s.active_days} active ${s.active_days === 1 ? 'day' : 'days'} across ${s.year}.`),
                2
            ));

            const card = el('div', 'wrapped-card wrapped-heatmap-card');
            const grid = el('div', 'wrapped-heatmap');
            grid.setAttribute('role', 'group');
            grid.setAttribute('aria-label', `Contribution heatmap for ${s.year}`);
            buildHeatmapCells(grid, s.daily_counts, s.year);
            card.appendChild(grid);

            const legend = el('div', 'wrapped-heatmap-legend');
            legend.appendChild(el(
                'span',
                'wrapped-heatmap-legend-label',
                `${s.active_days} active ${s.active_days === 1 ? 'day' : 'days'}`
            ));
            const scale = el('span', 'wrapped-heatmap-scale');
            scale.appendChild(el('span', undefined, 'Less'));
            for (let level = 0; level <= 4; level++) {
                const swatch = el('span', 'wrapped-heatmap-swatch' + (level > 0 ? ` wrapped-heat-l${level}` : ''));
                swatch.setAttribute('aria-hidden', 'true');
                scale.appendChild(swatch);
            }
            scale.appendChild(el('span', undefined, 'More'));
            legend.appendChild(scale);
            card.appendChild(legend);

            inner.appendChild(reveal(card, 3));
        });
    }

    function buildFinaleSlide(s: YearStatsResponse): HTMLElement {
        return createSlide('finale', (inner) => {
            inner.appendChild(reveal(el('p', 'wrapped-eyebrow', "That's a wrap"), 0));
            inner.appendChild(reveal(el('h2', 'wrapped-title', `${s.year} in code.`), 1));

            const recap = el('p', 'wrapped-recap');
            appendParts(recap, recapParts(s, 'you'));
            inner.appendChild(reveal(recap, 2));

            const actions = el('div', 'wrapped-finale-actions');

            const shareBtn = el('button', 'wrapped-share-btn');
            shareBtn.type = 'button';
            shareBtn.appendChild(createShareIcon());
            shareBtn.appendChild(document.createTextNode('Share your Wrapped'));

            const shareStatus = el('p', 'wrapped-share-status');
            shareStatus.setAttribute('aria-live', 'polite');
            shareBtn.addEventListener('click', () => {
                void handleShare(s, shareStatus);
            });

            actions.appendChild(shareBtn);
            actions.appendChild(shareStatus);

            const row = el('div', 'wrapped-finale-row');
            const backLink = el('a', 'wrapped-ghost-btn', 'Back to Year Overview');
            backLink.setAttribute('href', '/year-overview');

            const yearWrap = el('label', 'wrapped-finale-year');
            yearWrap.appendChild(document.createTextNode('Year'));
            yearWrap.appendChild(createFinaleYearSelect());

            row.appendChild(backLink);
            row.appendChild(yearWrap);
            actions.appendChild(row);
            inner.appendChild(reveal(actions, 3));
        });
    }

    function buildSlides(s: YearStatsResponse): HTMLElement[] {
        return [
            buildCoverSlide(s),
            buildCommitsSlide(s),
            buildConsistencySlide(s),
            buildPeakSlide(s),
            buildMonthlySlide(s),
            buildReposSlide(s),
            buildHeatmapSlide(s),
            buildFinaleSlide(s),
        ];
    }

    // ── Count-up animation ──

    function animateCountUp(node: HTMLElement, target: number): void {
        if (prefersReducedMotion() || !Number.isFinite(target)) {
            node.textContent = formatNumber(target);
            return;
        }
        const duration = 950;
        const start = performance.now();
        const tick = (now: number): void => {
            if (!node.isConnected) return;
            const t = Math.min(1, (now - start) / duration);
            const eased = 1 - Math.pow(1 - t, 3);
            node.textContent = formatNumber(target * eased);
            if (t < 1) window.requestAnimationFrame(tick);
        };
        node.textContent = '0';
        window.requestAnimationFrame(tick);
    }

    function runCountUps(slide: HTMLElement): void {
        const nodes = slide.querySelectorAll<HTMLElement>('[data-countup]');
        nodes.forEach((node) => {
            if (node.dataset.countupDone === '1') return;
            node.dataset.countupDone = '1';
            const target = Number(node.dataset.countup);
            animateCountUp(node, target);
        });
    }

    // ── Slide navigation ──

    function updateProgressUi(index: number): void {
        const segments = progress.querySelectorAll<HTMLButtonElement>('.wrapped-progress-seg');
        segments.forEach((segment, i) => {
            segment.classList.toggle('is-active', i === index);
            segment.classList.toggle('is-done', i < index);
            if (i === index) {
                segment.setAttribute('aria-current', 'step');
            } else {
                segment.removeAttribute('aria-current');
            }
        });
    }

    function setActiveSlide(index: number): void {
        if (index < 0 || index >= slideCount) return;
        currentSlide = index;
        const slides = Array.from(deck.children) as HTMLElement[];
        slides.forEach((slide, i) => {
            slide.classList.toggle('is-active', i === index);
        });
        const active = slides[index];
        if (active) runCountUps(active);
        updateProgressUi(index);
        counter.textContent = `${index + 1} / ${slideCount}`;
        prevBtn.disabled = index === 0;
        nextBtn.disabled = index === slideCount - 1;
    }

    function syncSlideFromScroll(): void {
        if (deck.hidden) return;
        const width = deck.clientWidth || 1;
        const index = Math.round(deck.scrollLeft / width);
        const clamped = Math.max(0, Math.min(slideCount - 1, index));
        if (clamped !== currentSlide) setActiveSlide(clamped);
    }

    function goToSlide(index: number): void {
        if (deck.hidden) return;
        const target = Math.max(0, Math.min(slideCount - 1, index));
        if (target === currentSlide && navTarget === null) return;

        setActiveSlide(target);
        navTarget = target;

        if (navTimer !== null) {
            window.clearTimeout(navTimer);
            navTimer = null;
        }

        const finish = (): void => {
            navTarget = null;
            if (navTimer !== null) {
                window.clearTimeout(navTimer);
                navTimer = null;
            }
            syncSlideFromScroll();
        };

        if (prefersReducedMotion()) {
            deck.scrollLeft = target * deck.clientWidth;
            finish();
            return;
        }

        deck.scrollTo({ left: target * deck.clientWidth, behavior: 'smooth' });
        navTimer = window.setTimeout(finish, 620);
    }

    // ── State panels ──

    function hideChrome(): void {
        deck.hidden = true;
        controls.hidden = true;
        progress.hidden = true;
    }

    function showStateBase(): void {
        hideChrome();
        state.hidden = false;
        state.replaceChildren();
    }

    function showLoading(year: string): void {
        showStateBase();
        state.setAttribute('aria-busy', 'true');
        const spinner = el('div', 'wrapped-spinner');
        spinner.setAttribute('aria-hidden', 'true');
        state.appendChild(spinner);
        state.appendChild(el('p', 'wrapped-state-text', `Loading your ${year} commits…`));
    }

    function showError(year: string): void {
        showStateBase();
        state.removeAttribute('aria-busy');

        state.appendChild(el('h2', 'wrapped-state-title', "Couldn't load your Wrapped"));
        state.appendChild(el(
            'p',
            'wrapped-state-text',
            `We couldn't fetch your ${year} stats. Check your connection and try again.`
        ));

        const actions = el('div', 'wrapped-state-actions');
        const retryBtn = el('button', 'wrapped-primary-btn', 'Try again');
        retryBtn.type = 'button';
        retryBtn.addEventListener('click', () => {
            void loadStats(currentYear);
        });
        const backLink = el('a', 'wrapped-ghost-btn', 'Back to Year Overview');
        backLink.setAttribute('href', '/year-overview');
        actions.appendChild(retryBtn);
        actions.appendChild(backLink);
        state.appendChild(actions);
    }

    function showEmpty(s: YearStatsResponse): void {
        showStateBase();
        state.removeAttribute('aria-busy');

        const backfilling = !!s.backfill && (s.backfill.status === 'pending' || s.backfill.status === 'running');

        state.appendChild(el('h2', 'wrapped-state-title', `No commits for ${s.year} yet`));
        state.appendChild(el(
            'p',
            'wrapped-state-text',
            backfilling
                ? `We're still catching up on your commit history for ${s.year}. Your Wrapped will appear here as soon as the backfill finishes.`
                : `There aren't any commits recorded for ${s.year} in your tracked repositories. Try another year, or refresh your data from Year Overview.`
        ));

        const actions = el('div', 'wrapped-state-actions');
        const pickBtn = el('button', 'wrapped-primary-btn', 'Choose another year');
        pickBtn.type = 'button';
        pickBtn.addEventListener('click', () => {
            topSelect?.focus();
        });
        const backLink = el('a', 'wrapped-ghost-btn', 'Open Year Overview');
        backLink.setAttribute('href', '/year-overview');
        actions.appendChild(pickBtn);
        actions.appendChild(backLink);
        state.appendChild(actions);
    }

    // ── Backfill pill + polling ──

    function showPill(text: string, isError: boolean): void {
        backfillText.textContent = text;
        backfillPill.classList.toggle('is-error', isError);
        backfillPill.hidden = false;
    }

    function hidePill(): void {
        backfillPill.hidden = true;
        backfillPill.classList.remove('is-error');
    }

    function stopBackfillPolling(): void {
        if (backfillTimer !== null) {
            window.clearTimeout(backfillTimer);
            backfillTimer = null;
        }
    }

    function scheduleBackfillPoll(gen: number): void {
        stopBackfillPolling();
        backfillTimer = window.setTimeout(() => {
            backfillTimer = null;
            void pollBackfill(gen);
        }, BACKFILL_POLL_INTERVAL_MS);
    }

    async function pollBackfill(gen: number): Promise<void> {
        if (gen !== loadGeneration) return;
        backfillAttempts++;

        try {
            const response = await fetch('/year-overview/backfill-status', {
                headers: { Accept: 'application/json' },
            });
            if (!response.ok) throw new Error('Backfill status failed: ' + response.status);
            const info = (await response.json()) as BackfillInfo;
            if (gen !== loadGeneration) return;

            if (info.status === 'done') {
                stopBackfillPolling();
                hidePill();
                void loadStats(currentYear);
                return;
            }
            if (info.status === 'error') {
                stopBackfillPolling();
                showPill('Some commit history could not be loaded — showing what we have.', true);
                return;
            }

            showPill('Catching up on your commit history…', false);
            if (backfillAttempts >= MAX_BACKFILL_POLLS) {
                stopBackfillPolling();
                hidePill();
                return;
            }
            scheduleBackfillPoll(gen);
        } catch {
            if (gen !== loadGeneration) return;
            if (backfillAttempts >= MAX_BACKFILL_POLLS) {
                stopBackfillPolling();
                showPill("Couldn't check sync progress — showing what we have.", true);
                return;
            }
            scheduleBackfillPoll(gen);
        }
    }

    function handleBackfill(s: YearStatsResponse, gen: number): void {
        const info = s.backfill;
        if (gen !== loadGeneration) return;

        if (!info || info.status === 'done') {
            stopBackfillPolling();
            hidePill();
            return;
        }

        if (info.status === 'error') {
            stopBackfillPolling();
            showPill('Some commit history could not be loaded — showing what we have.', true);
            return;
        }

        backfillAttempts = 0;
        showPill('Catching up on your commit history…', false);
        scheduleBackfillPoll(gen);
    }

    // ── Rendering ──

    function renderDeck(s: YearStatsResponse): void {
        hidePill();

        if (navTimer !== null) {
            window.clearTimeout(navTimer);
            navTimer = null;
        }
        navTarget = null;

        state.hidden = true;
        state.removeAttribute('aria-busy');
        state.replaceChildren();
        deck.hidden = false;
        controls.hidden = false;
        progress.hidden = false;

        selects = topSelect ? [topSelect] : [];
        pendingFinaleSelect = null;

        const slides = buildSlides(s);
        slideCount = slides.length;

        slides.forEach((slide, index) => {
            slide.setAttribute('role', 'group');
            slide.setAttribute('aria-roledescription', 'slide');
            slide.setAttribute('aria-label', `${index + 1} of ${slides.length}: ${SLIDE_LABELS[index] || ''}`);
        });

        deck.replaceChildren(...slides);

        progress.replaceChildren();
        for (let i = 0; i < slideCount; i++) {
            const segment = el('button', 'wrapped-progress-seg');
            segment.type = 'button';
            segment.setAttribute('aria-label', `Go to slide ${i + 1} of ${slideCount}`);
            const track = el('span', 'wrapped-progress-track');
            track.appendChild(el('span', 'wrapped-progress-fill'));
            segment.appendChild(track);
            segment.addEventListener('click', () => goToSlide(i));
            progress.appendChild(segment);
        }

        if (pendingFinaleSelect) {
            selects.push(pendingFinaleSelect);
            pendingFinaleSelect = null;
        }
        setSelectsYear(currentYear);

        currentSlide = 0;
        deck.scrollLeft = 0;
        lastDeckWidth = deck.clientWidth;
        setActiveSlide(0);
    }

    // ── Backfill pill polling helpers above ──

    function setSelectsYear(year: string): void {
        for (const select of selects) {
            const hasOption = Array.from(select.options).some((option) => option.value === year);
            if (!hasOption) {
                const option = document.createElement('option');
                option.value = year;
                option.textContent = year;
                select.appendChild(option);
            }
            select.value = year;
        }
    }

    function updateUrl(year: string): void {
        try {
            const url = new URL(window.location.href);
            url.searchParams.set('year', year);
            window.history.replaceState(null, '', url.pathname + url.search);
        } catch {
            /* ignore history failures */
        }
    }

    // ── Data loading ──

    async function loadStats(year: string): Promise<void> {
        currentYear = year;
        stats = null;
        const gen = ++loadGeneration;

        if (navTimer !== null) {
            window.clearTimeout(navTimer);
            navTimer = null;
        }
        navTarget = null;

        if (abortController) abortController.abort();
        const controller = new AbortController();
        abortController = controller;

        stopBackfillPolling();
        hidePill();
        showLoading(year);

        try {
            const response = await fetch(`/year-overview/stats?year=${encodeURIComponent(year)}`, {
                headers: { Accept: 'application/json' },
                signal: controller.signal,
            });
            if (!response.ok) throw new Error('Stats request failed: ' + response.status);
            const raw = (await response.json()) as YearStatsResponse;
            if (gen !== loadGeneration) return;

            const normalized = normalizeStats(raw, year);
            stats = normalized;

            if (normalized.total_commits <= 0 || normalized.active_days <= 0) {
                showEmpty(normalized);
            } else {
                renderDeck(normalized);
            }

            handleBackfill(normalized, gen);
        } catch (err) {
            if ((err as Error).name === 'AbortError') return;
            if (gen !== loadGeneration) return;
            stats = null;
            showError(year);
        }
    }

    // ── Sharing ──

    async function handleShare(s: YearStatsResponse, statusNode: HTMLElement): Promise<void> {
        const text = recapPlainText(s, 'I');
        const title = `GitLens Wrapped ${s.year}`;

        if (typeof navigator.share === 'function') {
            try {
                await navigator.share({ title, text });
                statusNode.textContent = 'Shared!';
                return;
            } catch (err) {
                if (err instanceof DOMException && err.name === 'AbortError') {
                    return; // user dismissed the share sheet
                }
                // otherwise fall back to copying
            }
        }

        try {
            if (navigator.clipboard && typeof navigator.clipboard.writeText === 'function') {
                await navigator.clipboard.writeText(text);
                statusNode.textContent = 'Copied to clipboard!';
                return;
            }
        } catch {
            /* fall through to legacy copy */
        }

        const textarea = document.createElement('textarea');
        textarea.value = text;
        textarea.setAttribute('readonly', '');
        textarea.style.position = 'fixed';
        textarea.style.top = '-1000px';
        textarea.style.opacity = '0';
        document.body.appendChild(textarea);
        textarea.select();
        let copied = false;
        try {
            copied = document.execCommand('copy');
        } catch {
            copied = false;
        }
        textarea.remove();
        statusNode.textContent = copied
            ? 'Copied to clipboard!'
            : 'Could not copy — select the recap text to share it.';
    }

    // ── Event wiring ──

    function onYearSelectChange(ev: Event): void {
        const target = ev.target as HTMLSelectElement | null;
        const year = target?.value || '';
        if (!/^\d{4}$/.test(year)) return;

        if (year === currentYear && stats !== null) {
            setSelectsYear(year);
            return;
        }

        currentYear = year;
        setSelectsYear(year);
        updateUrl(year);
        void loadStats(year);
    }

    if (topSelect) {
        topSelect.addEventListener('change', onYearSelectChange);
    }

    prevBtn.addEventListener('click', () => goToSlide(currentSlide - 1));
    nextBtn.addEventListener('click', () => goToSlide(currentSlide + 1));

    deck.addEventListener('scroll', () => {
        if (navTarget !== null || scrollRafPending) return;
        scrollRafPending = true;
        window.requestAnimationFrame(() => {
            scrollRafPending = false;
            if (navTarget !== null) return;
            syncSlideFromScroll();
        });
    }, { passive: true });

    window.addEventListener('keydown', (ev: KeyboardEvent) => {
        if (ev.defaultPrevented || ev.altKey || ev.ctrlKey || ev.metaKey) return;
        const target = ev.target as HTMLElement | null;
        if (target && (
            target.tagName === 'INPUT' ||
            target.tagName === 'TEXTAREA' ||
            target.tagName === 'SELECT' ||
            target.isContentEditable
        )) {
            return;
        }
        if (deck.hidden) return;

        if (ev.key === 'ArrowLeft') {
            ev.preventDefault();
            goToSlide(currentSlide - 1);
        } else if (ev.key === 'ArrowRight') {
            ev.preventDefault();
            goToSlide(currentSlide + 1);
        }
    });

    window.addEventListener('resize', () => {
        if (deck.hidden) return;
        const width = deck.clientWidth;
        if (width === lastDeckWidth) return;
        lastDeckWidth = width;
        if (navTarget === null) {
            deck.scrollLeft = currentSlide * width;
        }
    });

    // ── Go ──

    setSelectsYear(currentYear);
    void loadStats(currentYear);
}

if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', initWrapped);
} else {
    initWrapped();
}
