// fork: the collapsible admin sidebar. Collapsed, it's an icon strip that
// slides the full menu out while the pointer is on it (data-peek; CSS);
// the arrow pins it open or collapses it. The choice is kept in localStorage, and base.html restores
// it before the page is drawn. Phones keep upstream's slide-in menu.

const KEY = 'lm_sidebar';
const app = document.getElementById('app');
const btn = app?.querySelector('aside[data-sidebar] [data-sidebar-collapse]');

// Collapsing for wider screens only (as the CSS).
const desktop = window.matchMedia('(min-width: 770px)');

if (btn) {
  const aside = btn.closest('aside');
  const sections = [...aside.querySelectorAll('nav details')];

  // The server opens the current page's section. In the strip, sections
  // start closed, so the slid-out menu doesn't jump; pinned, it's open.
  sections.filter((d) => d.open).forEach((d) => { d.dataset.current = ''; });
  const sync = () => {
    const strip = app.hasAttribute('data-sidebar-collapsed') && desktop.matches;
    sections.forEach((d) => { d.open = !strip && d.hasAttribute('data-current'); });
  };

  const setCollapsed = (on) => {
    app.toggleAttribute('data-sidebar-collapsed', on);
    if (on) {
      localStorage.setItem(KEY, 'collapsed');
    } else {
      localStorage.removeItem(KEY);
    }
    const label = on ? btn.dataset.labelExpand : btn.dataset.labelCollapse;
    btn.setAttribute('aria-label', label);
    btn.title = label;
    btn.setAttribute('aria-expanded', String(!on));
    sync();
  };

  setCollapsed(app.hasAttribute('data-sidebar-collapsed'));
  desktop.addEventListener('change', sync);

  // Sliding out starts from the menu items, after a short pause (so
  // passing over doesn't trigger it), never from the logo row: the arrow
  // there stays put and clickable. It stays out while the pointer is
  // anywhere on the sidebar.
  const nav = aside.querySelector('nav');
  let timer;
  nav.addEventListener('mouseenter', () => {
    if (app.hasAttribute('data-sidebar-collapsed')) {
      timer = setTimeout(() => aside.setAttribute('data-peek', ''), 120);
    }
  });
  aside.addEventListener('mouseleave', () => {
    clearTimeout(timer);
    aside.removeAttribute('data-peek');
  });

  btn.addEventListener('click', () => {
    clearTimeout(timer);
    aside.removeAttribute('data-peek');
    setCollapsed(!app.hasAttribute('data-sidebar-collapsed'));
    btn.blur();
  });
}
