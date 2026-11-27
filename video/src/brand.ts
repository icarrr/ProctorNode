/**
 * BRAND — the one file to edit per project (together with site.ts and the COPY block in Story.tsx).
 * Everything visible that names or colours the business reads from here.
 */
export const BRAND = {
  /** Full business / product name: end card, shop sign. */
  name: 'ProctorNode',
  /** Short name the character uses. */
  short: 'ProctorNode',
  /** Small caps line under the name on the opening card. */
  eyebrow: 'Proctoring ruang ujian',
  /** Line under the name on the end card (hero claim: watch, lock, prepare a whole room). */
  tagline: 'Pantau, kunci & awasi PC ujian',
  /** Pill on the end card (CTA). Set to '' to hide it. */
  cta: 'Download gratis · proctornode.vercel.app',
  /** Text in the fake browser address bar (Showcase). */
  urlLabel: 'proctornode.vercel.app',
  /** Logo path relative to public/ (sync.sh copies the site into public/site/). */
  logo: 'site/brand/logo.svg',
  colors: {
    dark: '#0b0f19', // Obsidian dark background
    dark2: '#1e1b4b', // radial-gradient highlight (indigo)
    accent: '#6366f1', // --gradient-accent start (also the character's hoodie)
    accentLight: '#a5b4fc',
    accentDeep: '#4f46e5', // --color-accent (light theme)
    cream: '#f8fafc',
  },
};

export const ACCENT_GRAD = `linear-gradient(135deg, ${BRAND.colors.accentLight} 0%, ${BRAND.colors.accent} 50%, #8b5cf6 100%)`;
export const BG = `radial-gradient(ellipse at center, ${BRAND.colors.dark2} 0%, ${BRAND.colors.dark} 70%)`;
