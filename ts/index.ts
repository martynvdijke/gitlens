import './main.js';
import { initMobileNav } from './nav.js';

if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', () => {
        initMobileNav();
    });
} else {
    initMobileNav();
}
