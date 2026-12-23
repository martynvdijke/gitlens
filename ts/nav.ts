// General site mobile navigation:
// - syncs the active tab on desktop tab bar + mobile bottom bar after HTMX swaps
// - powers the "More" bottom sheet (accessibility, focus trap, scroll lock)

function normalizePath(pathname: string): string {
    let path = (pathname || '/').split('?')[0].split('#')[0];
    if (path.length > 1) {
        path = path.replace(/\/+$/, '');
    }
    return path || '/';
}

function routeMatches(route: string, path: string): boolean {
    const clean = normalizePath(route);
    if (clean === '/') return path === '/';
    return path === clean || path.startsWith(clean + '/');
}

function prefersReducedMotion(): boolean {
    try {
        return window.matchMedia('(prefers-reduced-motion: reduce)').matches;
    } catch {
        return false;
    }
}

export function initMobileNav(): void {
    const moreBtn = document.getElementById('bottom-more-btn') as HTMLButtonElement | null;
    const sheet = document.getElementById('bottom-more-sheet') as HTMLDivElement | null;
    const panel = sheet?.querySelector<HTMLElement>('.bottom-sheet-panel') ?? null;

    const tabLinks = Array.from(document.querySelectorAll<HTMLElement>('#tab-bar .nav-link'));
    const primaryLinks = Array.from(
        document.querySelectorAll<HTMLElement>('#bottom-nav .bottom-nav-link[data-nav-route]')
    );
    const sheetLinks = Array.from(
        document.querySelectorAll<HTMLElement>('#bottom-more-sheet .bottom-sheet-link[data-nav-route]')
    );

    let sheetOpen = false;
    let closeTimer: number | null = null;

    // ── Active tab sync ──────────────────────────────────────────

    function applyActive(link: HTMLElement, route: string, path: string): boolean {
        const active = routeMatches(route, path);
        link.classList.toggle('active', active);
        if (active) {
            link.setAttribute('aria-current', 'page');
        } else {
            link.removeAttribute('aria-current');
        }
        return active;
    }

    function syncActiveNav(): void {
        const path = normalizePath(window.location.pathname);
        let moreSectionActive = false;

        for (const link of tabLinks) {
            applyActive(link, link.getAttribute('href') || '', path);
        }

        for (const link of primaryLinks) {
            applyActive(link, link.dataset.navRoute || '', path);
        }

        for (const link of sheetLinks) {
            const active = applyActive(link, link.dataset.navRoute || '', path);
            if (active) moreSectionActive = true;
        }

        if (moreBtn) {
            moreBtn.classList.toggle('is-section-active', moreSectionActive);
            // .active also matches the pull-to-refresh active-tab selector and
            // keeps the More slot visually highlighted while on a sheet route.
            moreBtn.classList.toggle('active', moreSectionActive);
        }
    }

    // ── Bottom sheet ─────────────────────────────────────────────

    function lockPageScroll(locked: boolean): void {
        document.documentElement.classList.toggle('bottom-sheet-open', locked);
        document.body.classList.toggle('bottom-sheet-open', locked);
    }

    function focusableInPanel(): HTMLElement[] {
        if (!panel) return [];
        const nodes = Array.from(panel.querySelectorAll<HTMLElement>(
            'a[href], button:not([disabled]), [tabindex]:not([tabindex="-1"])'
        ));
        return nodes.filter((node) => node.getClientRects().length > 0);
    }

    function openSheet(): void {
        if (!sheet || !moreBtn || sheetOpen) return;
        if (closeTimer !== null) {
            window.clearTimeout(closeTimer);
            closeTimer = null;
        }
        sheetOpen = true;
        sheet.hidden = false;
        // Force a frame so the entrance transition runs from the closed state.
        void sheet.offsetHeight;
        sheet.classList.add('is-open');
        moreBtn.setAttribute('aria-expanded', 'true');
        lockPageScroll(true);

        if (panel) {
            panel.focus({ preventScroll: true });
        }
    }

    function closeSheet(restoreFocus: boolean): void {
        if (!sheet || !moreBtn || !sheetOpen) return;
        sheetOpen = false;
        sheet.classList.remove('is-open');
        moreBtn.setAttribute('aria-expanded', 'false');
        lockPageScroll(false);

        if (restoreFocus) {
            moreBtn.focus({ preventScroll: true });
        }

        if (prefersReducedMotion()) {
            sheet.hidden = true;
            return;
        }
        closeTimer = window.setTimeout(() => {
            closeTimer = null;
            if (!sheetOpen && sheet) sheet.hidden = true;
        }, 260);
    }

    if (moreBtn && sheet) {
        moreBtn.addEventListener('click', () => {
            if (sheetOpen) {
                closeSheet(true);
            } else {
                openSheet();
            }
        });

        sheet.querySelectorAll<HTMLElement>('[data-bottom-sheet-close]').forEach((el) => {
            el.addEventListener('click', () => closeSheet(true));
        });

        for (const link of sheetLinks) {
            link.addEventListener('click', () => closeSheet(false));
        }

        document.addEventListener('keydown', (ev: KeyboardEvent) => {
            if (!sheetOpen) return;
            if (ev.key === 'Escape') {
                ev.preventDefault();
                closeSheet(true);
                return;
            }
            if (ev.key !== 'Tab' || !panel) return;

            const focusables = focusableInPanel();
            if (focusables.length === 0) {
                ev.preventDefault();
                panel.focus();
                return;
            }
            const first = focusables[0];
            const last = focusables[focusables.length - 1];
            const active = document.activeElement as HTMLElement | null;

            if (ev.shiftKey) {
                if (!active || active === first || active === panel || !panel.contains(active)) {
                    ev.preventDefault();
                    last.focus();
                }
            } else if (active === last) {
                ev.preventDefault();
                first.focus();
            }
        });

        const desktopQuery = window.matchMedia('(min-width: 768px)');
        desktopQuery.addEventListener('change', (ev: MediaQueryListEvent) => {
            if (ev.matches && sheetOpen) closeSheet(false);
        });
    }

    // ── Keep nav in sync after HTMX navigation / history changes ──

    document.addEventListener('htmx:afterSwap', () => {
        syncActiveNav();
    });
    document.addEventListener('htmx:afterSettle', () => {
        syncActiveNav();
        if (sheetOpen) closeSheet(false);
    });
    document.addEventListener('htmx:pushedIntoHistory', () => {
        syncActiveNav();
    });
    document.addEventListener('htmx:replacedInHistory', () => {
        syncActiveNav();
    });
    document.addEventListener('htmx:historyRestore', () => {
        syncActiveNav();
    });
    window.addEventListener('popstate', () => {
        syncActiveNav();
    });

    // Initial paint: mark the current route active in both navs.
    syncActiveNav();
}
