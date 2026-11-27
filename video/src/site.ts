/**
 * SITE — how the real ProctorNode page (site/public/index.html) is driven.
 * A selector that matches nothing is skipped (no crash); its clicks are dropped.
 */
export const SITE = {
  /** Entry page under public/ (scripts/sync.sh copies the site into public/site/). */
  entry: 'site/index.html',

  /**
   * Named click/hover targets, measured at scroll 0 (viewport coords = document coords there).
   * navDownload sits in the sticky top bar, so it stays at the same spot while scrolling.
   */
  targets: {
    heroCta: '[data-hero-download]', // "Download ProctorNode" in the hero
    ghost: '.hero .btn-ghost', // "See what it does"
    navDownload: '.topbar .btn-sm', // sticky "Download" button
    dlButton: '[data-dl-button]', // "All downloads" in the download card
  } as Record<string, string>,

  /** Named scroll stops (document y of each element's top). */
  sections: {
    preview: '.preview',
    features: '#features',
    how: '#how',
    platforms: '#platforms',
    download: '#download',
    run: '.run',
  } as Record<string, string>,

  /** The site has no auto-popup and no lightbox. */
  popup: '',
  lightbox: '',

  suppressKeys: {} as Record<string, string>,

  /** Hover looks applied inline when the cursor is over a target (CSS :hover can't be triggered). */
  hoverStyles: {
    heroCta: { transform: 'translateY(-2px)', boxShadow: '0 12px 32px rgba(99,102,241,.55)' },
    navDownload: { transform: 'translateY(-1px)', boxShadow: '0 8px 22px rgba(99,102,241,.55)' },
    dlButton: { transform: 'translateY(-2px)', boxShadow: '0 12px 32px rgba(99,102,241,.55)' },
  } as Record<string, Partial<CSSStyleDeclaration>>,

  /** Extra CSS injected into the page (none needed). */
  extraCss: '',
};
