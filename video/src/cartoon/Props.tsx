import React from 'react';
import { Img, interpolate, random, spring, staticFile, useCurrentFrame, useVideoConfig } from 'remotion';
import { LivePage, Script } from '../LivePage';
import { FONT_SANS } from '../theme';
import { track, VIEWPORT } from '../timeline';
import type { Timeline } from '../timeline';
import { ArrowCursor } from '../Cursor';
import { Sfx } from './Sfx';
import { BRAND } from '../brand';

const INK = '#1c1c1c';

/** Chunky cartoon phone holding the real mobile page. (x, y) = top-left of the body. */
export const CartoonPhone: React.FC<{ x: number; y: number; scale: number; script: Script; hands?: boolean }> = ({ x, y, scale, script, hands }) => {
  const vp = VIEWPORT.mobile;
  const bez = 18;
  const W = vp.w * scale + bez * 2, H = vp.h * scale + bez * 2;
  return (
    <div style={{ position: 'absolute', left: x, top: y, width: W, height: H }}>
      <div style={{ position: 'absolute', inset: 0, borderRadius: 56, background: '#1f1f1f', border: `7px solid ${INK}`, boxShadow: '14px 16px 0 rgba(0,0,0,.18)' }} />
      <LivePage device="mobile" x={bez} y={bez} scale={scale} script={script} radius={40} sfx />
      <div style={{ position: 'absolute', left: '50%', top: bez + 10, transform: 'translateX(-50%)', width: 110, height: 28, borderRadius: 16, background: '#111' }} />
      {hands && (
        <>
          <Thumb style={{ left: -46, top: H * 0.58 }} />
          <Thumb style={{ right: -46, top: H * 0.5 }} flip />
        </>
      )}
    </div>
  );
};

const Thumb: React.FC<{ style: React.CSSProperties; flip?: boolean }> = ({ style, flip }) => (
  <svg width={110} height={200} viewBox="0 0 110 200" style={{ position: 'absolute', ...style, transform: flip ? 'scaleX(-1)' : undefined }}>
    <path d="M10 200 V60 q0 -40 40 -40 q40 0 40 40 v30 q0 20 -20 20 h-20 v90z" fill="#c68b59" stroke={INK} strokeWidth={7} strokeLinejoin="round" />
  </svg>
);

/** Cartoon laptop holding the real desktop page. (x, y) = top-left of the lid. */
export const CartoonLaptop: React.FC<{ x: number; y: number; scale: number; script: Script }> = ({ x, y, scale, script }) => {
  const vp = VIEWPORT.desktop;
  const bez = 22;
  const W = vp.w * scale + bez * 2, H = vp.h * scale + bez * 2;
  return (
    <div style={{ position: 'absolute', left: x, top: y, width: W, height: H + 50 }}>
      <div style={{ position: 'absolute', left: 0, top: 0, width: W, height: H, borderRadius: 26, background: '#2a2a2a', border: `7px solid ${INK}` }} />
      <LivePage device="desktop" x={bez} y={bez} scale={scale} script={script} radius={6} sfx />
      <svg width={W + 160} height={60} style={{ position: 'absolute', left: -80, top: H - 6, overflow: 'visible' }}>
        <path d={`M80 0 H${W + 80} L${W + 156} 40 q0 14 -14 14 H18 q-14 0 -14 -14z`} fill="#bdbdbd" stroke={INK} strokeWidth={7} strokeLinejoin="round" />
        <rect x={(W + 160) / 2 - 80} y={6} width={160} height={12} rx={6} fill="#8d8d8d" />
      </svg>
    </div>
  );
};

/** Little moth fluttering out of the empty wallet. */
export const Moth: React.FC<{ x: number; y: number; from: number }> = ({ x, y, from }) => {
  const frame = useCurrentFrame();
  const { fps } = useVideoConfig();
  const t = frame / fps - from;
  if (t < 0 || t > 3) return null;
  const px = x + t * 120 + Math.sin(t * 6) * 30;
  const py = y - t * 160;
  const flap = Math.abs(Math.sin(t * 30));
  return (
    <svg width={80} height={60} viewBox="-40 -30 80 60" style={{ position: 'absolute', left: px - 40, top: py - 30, opacity: interpolate(t, [0, 0.2, 2.6, 3], [0, 1, 1, 0]) }}>
      <ellipse rx={30} ry={22 * flap + 4} cx={-16} fill="#d8d0c0" stroke={INK} strokeWidth={4} />
      <ellipse rx={30} ry={22 * flap + 4} cx={16} fill="#d8d0c0" stroke={INK} strokeWidth={4} />
      <ellipse rx={7} ry={16} fill="#8a7f6c" stroke={INK} strokeWidth={4} />
    </svg>
  );
};

/** Falling coins + confetti from `from` seconds, across a `w`×`h` frame (portrait: 1080×1920). */
export const CoinRain: React.FC<{ from: number; w?: number; h?: number }> = ({ from, w = 1920, h = 1080 }) => {
  const frame = useCurrentFrame();
  const { fps } = useVideoConfig();
  const t = frame / fps - from;
  if (t < 0) return null;
  return (
    <>
      {Array.from({ length: 34 }).map((_, i) => {
        const delay = random(`d${i}`) * 2.2;
        const tt = t - delay;
        if (tt < 0) return null;
        const x = random(`x${i}`) * w;
        const y = -80 + tt * (380 + random(`v${i}`) * 260);
        if (y > h + 70) return null;
        const coin = i % 3 !== 0;
        const rot = tt * (200 + random(`r${i}`) * 300);
        return coin ? (
          <svg key={i} width={70} height={70} viewBox="-35 -35 70 70" style={{ position: 'absolute', left: x - 35, top: y - 35 }}>
            <g transform={`scale(${Math.cos((rot * Math.PI) / 180)} 1)`}>
              <circle r={28} fill="#e6c878" stroke={INK} strokeWidth={5} />
              <circle r={18} fill="none" stroke="#a8842f" strokeWidth={4} />
              <text y={7} textAnchor="middle" fontFamily={FONT_SANS} fontWeight={700} fontSize={18} fill="#7a5d1c">Rp</text>
            </g>
          </svg>
        ) : (
          <div key={i} style={{
            position: 'absolute', left: x, top: y, width: 18, height: 30, borderRadius: 4,
            background: ['#c9a54a', '#25d366', '#e07a5f', '#2f3a4a'][i % 4], transform: `rotate(${rot}deg)`, border: `3px solid ${INK}`,
          }} />
        );
      })}
    </>
  );
};

/** Cartoon WhatsApp chat card (illustration, not the real wa.me page). */
export const ChatCard: React.FC<{ x: number; y: number; from: number; msgs: { t: number; me: boolean; text: string }[]; typing?: [number, number] }> = ({ x, y, from, msgs, typing }) => {
  const frame = useCurrentFrame();
  const { fps } = useVideoConfig();
  const t = frame / fps;
  const sounds = (
    <>
      <Sfx at={from} name="pop" volume={0.6} />
      {msgs.map((m, i) => <Sfx key={i} at={m.t} name="ping" volume={0.8} />)}
    </>
  );
  if (t < from) return sounds;
  const pop = spring({ frame: frame - from * fps, fps, config: { damping: 12 } });
  return (
    <>
    {sounds}
    <div style={{
      position: 'absolute', left: x, top: y, width: 620, borderRadius: 34, overflow: 'hidden',
      border: `7px solid ${INK}`, background: '#ece5dd', boxShadow: '14px 16px 0 rgba(0,0,0,.18)',
      transform: `scale(${pop})`, transformOrigin: '0% 50%', fontFamily: FONT_SANS,
    }}>
      <div style={{ background: '#075e54', color: '#fff', padding: '22px 28px', display: 'flex', alignItems: 'center', gap: 18 }}>
        <Img src={staticFile(BRAND.logo)} style={{ width: 58, height: 58, borderRadius: '50%', objectFit: 'cover', border: '3px solid #e6c878' }} />
        <div>
          <div style={{ fontWeight: 700, fontSize: 30 }}>{BRAND.name}</div>
          <div style={{ fontSize: 20, opacity: 0.85 }}>online</div>
        </div>
      </div>
      <div style={{ padding: 26, minHeight: 330, display: 'flex', flexDirection: 'column', gap: 18 }}>
        {msgs.filter((m) => t >= m.t).map((m, i) => {
          const s = spring({ frame: frame - m.t * fps, fps, config: { damping: 12 } });
          return (
            <div key={i} style={{
              alignSelf: m.me ? 'flex-end' : 'flex-start', maxWidth: '82%',
              background: m.me ? '#dcf8c6' : '#fff', border: `5px solid ${INK}`, borderRadius: 22,
              padding: '14px 20px', fontSize: 30, fontWeight: 600, color: INK,
              transform: `scale(${s})`, transformOrigin: m.me ? '100% 100%' : '0% 100%',
            }}>{m.text}</div>
          );
        })}
        {typing && t >= typing[0] && t < typing[1] && (
          <div style={{ alignSelf: 'flex-start', background: '#fff', border: `5px solid ${INK}`, borderRadius: 22, padding: '16px 22px', display: 'flex', gap: 10 }}>
            {[0, 1, 2].map((i) => (
              <div key={i} style={{ width: 14, height: 14, borderRadius: '50%', background: '#888', transform: `translateY(${Math.sin(t * 10 - i) * 5}px)` }} />
            ))}
          </div>
        )}
      </div>
    </div>
    </>
  );
};

// ---------------------------------------------------------------- ProctorNode props

/** Stack of exam papers held in the hand (local hand coords, like Wallet). `flutter` 0..1 shakes the top sheet. */
export const ExamPapers: React.FC<{ flutter?: number }> = ({ flutter = 0 }) => {
  const frame = useCurrentFrame();
  const wob = Math.sin(frame / 3) * 6 * flutter;
  return (
    <g transform="translate(-60 -78)">
      <rect x={10} y={14} width={104} height={128} rx={6} fill="#e8ecf5" stroke={INK} strokeWidth={5} transform="rotate(6 62 78)" />
      <rect x={4} y={8} width={104} height={128} rx={6} fill="#f4f6fb" stroke={INK} strokeWidth={5} transform="rotate(-4 56 72)" />
      <g transform={`rotate(${wob} 56 72)`}>
        <rect x={6} y={4} width={104} height={128} rx={6} fill="#fff" stroke={INK} strokeWidth={6} />
        <rect x={20} y={18} width={48} height={10} rx={5} fill={BRAND.colors.accent} />
        {[42, 60, 78, 96, 114].map((y) => <rect key={y} x={20} y={y} width={y % 36 === 6 ? 56 : 76} height={6} rx={3} fill="#b8bfd0" />)}
      </g>
    </g>
  );
};

type MonitorMode = 'alert' | 'ok';
/**
 * A small computer lab: `cols`×`rows` cartoon monitors. `alert`: screens flash with "?" and "!"
 * (worry). `ok`: from `from` seconds each screen pops to a green check or an indigo lock, one by one.
 */
export const LabMonitors: React.FC<{ x: number; y: number; scale?: number; mode: MonitorMode; from?: number; cols?: number; rows?: number }> = ({
  x, y, scale = 1, mode, from = 0, cols = 3, rows = 2,
}) => {
  const frame = useCurrentFrame();
  const { fps } = useVideoConfig();
  const t = frame / fps;
  const W = 170, H = 150, gap = 30;
  const total = cols * rows;
  return (
    <svg width={(cols * (W + gap)) * scale} height={(rows * (H + gap)) * scale} viewBox={`0 0 ${cols * (W + gap)} ${rows * (H + gap)}`}
      style={{ position: 'absolute', left: x, top: y, overflow: 'visible' }}>
      {Array.from({ length: total }).map((_, i) => {
        const c = i % cols, r = Math.floor(i / cols);
        const ox = c * (W + gap), oy = r * (H + gap);
        let screen = '#1e293b';
        let glyph: React.ReactNode = null;
        let pop = 1;
        if (mode === 'alert') {
          const on = Math.floor(t * 2.5 + i * 1.7) % 3 === 0;
          screen = on ? '#fde68a' : '#1e293b';
          glyph = <text x={W / 2} y={70} textAnchor="middle" fontFamily={FONT_SANS} fontWeight={800} fontSize={54} fill={on ? '#b45309' : '#64748b'}>{i % 2 ? '?' : '!'}</text>;
        } else {
          const at = from + i * 0.18;
          pop = spring({ frame: frame - at * fps, fps, config: { damping: 10 } });
          const lock = i % 3 === 1;
          screen = t >= at ? (lock ? '#e0e7ff' : '#dcfce7') : '#1e293b';
          glyph = t >= at ? (
            <g transform={`translate(${W / 2} 52) scale(${pop})`}>
              {lock ? (
                <>
                  <path d="M-16 -4 v-12 a16 16 0 0 1 32 0 v12" fill="none" stroke={BRAND.colors.accentDeep} strokeWidth={7} />
                  <rect x={-24} y={-6} width={48} height={36} rx={7} fill={BRAND.colors.accent} stroke={INK} strokeWidth={4} />
                </>
              ) : (
                <path d="M-22 2 l14 14 l28 -30" fill="none" stroke="#16a34a" strokeWidth={10} strokeLinecap="round" strokeLinejoin="round" />
              )}
            </g>
          ) : null;
        }
        return (
          <g key={i} transform={`translate(${ox} ${oy})`}>
            {c === 0 && <rect x={-20} y={138} width={cols * (W + gap) + 10} height={18} rx={6} fill="#a16207" stroke={INK} strokeWidth={5} />}
            <rect x={0} y={0} width={W} height={108} rx={12} fill="#cbd5e1" stroke={INK} strokeWidth={6} />
            <rect x={12} y={12} width={W - 24} height={84} rx={6} fill={screen} />
            <g transform="translate(0 0)">{glyph}</g>
            <rect x={W / 2 - 12} y={108} width={24} height={20} fill="#94a3b8" stroke={INK} strokeWidth={5} />
            <rect x={W / 2 - 44} y={126} width={88} height={14} rx={6} fill="#94a3b8" stroke={INK} strokeWidth={5} />
          </g>
        );
      })}
    </svg>
  );
};

/** Cartoon terminal window typing `lines` (one every `step` s from `from`); `note` appears after the last line. */
export const TerminalCard: React.FC<{ x: number; y: number; from: number; lines: string[]; note?: string; width?: number; step?: number }> = ({
  x, y, from, lines, note, width = 760, step = 1.3,
}) => {
  const frame = useCurrentFrame();
  const { fps } = useVideoConfig();
  const t = frame / fps;
  const CPS = 32; // characters per second
  const starts = lines.map((_, i) => from + 0.4 + i * step);
  const noteAt = starts[starts.length - 1] + step;
  const ticks = lines.flatMap((l, i) => Array.from({ length: Math.ceil(l.length / 4) }).map((_, k) => starts[i] + (k * 4) / CPS));
  const sounds = (
    <>
      <Sfx at={from} name="pop" volume={0.6} />
      {ticks.map((at, i) => <Sfx key={i} at={at} name="click" volume={0.25} />)}
      {note && <Sfx at={noteAt} name="ping" volume={0.7} />}
    </>
  );
  if (t < from) return sounds;
  const pop = spring({ frame: frame - from * fps, fps, config: { damping: 12 } });
  const mono = 'ui-monospace, SFMono-Regular, Menlo, Consolas, monospace';
  return (
    <>
      {sounds}
      <div style={{
        position: 'absolute', left: x, top: y, width, borderRadius: 26, overflow: 'hidden',
        border: `7px solid ${INK}`, background: '#0b0f19', boxShadow: '14px 16px 0 rgba(0,0,0,.18)',
        transform: `scale(${pop})`, transformOrigin: '50% 50%',
      }}>
        <div style={{ background: '#1e1b4b', padding: '16px 22px', display: 'flex', alignItems: 'center', gap: 12 }}>
          {['#f87171', '#fbbf24', '#4ade80'].map((c) => <div key={c} style={{ width: 18, height: 18, borderRadius: '50%', background: c, border: `3px solid ${INK}` }} />)}
          <Img src={staticFile(BRAND.logo)} style={{ width: 34, height: 34, borderRadius: 9, marginLeft: 14 }} />
          <div style={{ fontFamily: FONT_SANS, fontWeight: 700, fontSize: 24, color: '#e0e7ff' }}>{BRAND.name}</div>
        </div>
        <div style={{ padding: '24px 28px', minHeight: 190, fontFamily: mono, fontSize: 27, lineHeight: 1.55, color: '#e2e8f0' }}>
          {lines.map((l, i) => {
            if (t < starts[i]) return null;
            const n = Math.min(l.length, Math.floor((t - starts[i]) * CPS));
            const typing = n < l.length;
            return (
              <div key={i} style={{ whiteSpace: 'pre-wrap', wordBreak: 'break-all' }}>
                <span style={{ color: '#4ade80' }}>$ </span>{l.slice(0, n)}
                {typing && <span style={{ background: '#a5b4fc', color: '#a5b4fc' }}>_</span>}
              </div>
            );
          })}
          {note && t >= noteAt && (
            <div style={{ marginTop: 10, color: BRAND.colors.accentLight, fontWeight: 700, opacity: interpolate(t, [noteAt, noteAt + 0.3], [0, 1], { extrapolateRight: 'clamp' }) }}>{note}</div>
          )}
        </div>
      </div>
    </>
  );
};

/** Indigo/violet confetti from `from` seconds across a `w`×`h` frame. */
export const Confetti: React.FC<{ from: number; w?: number; h?: number }> = ({ from, w = 1920, h = 1080 }) => {
  const frame = useCurrentFrame();
  const { fps } = useVideoConfig();
  const t = frame / fps - from;
  if (t < 0) return null;
  const colors = [BRAND.colors.accent, '#8b5cf6', '#a5b4fc', '#4ade80', '#fbbf24', '#f8fafc'];
  return (
    <>
      {Array.from({ length: 46 }).map((_, i) => {
        const tt = t - random(`cd${i}`) * 2.2;
        if (tt < 0) return null;
        const x = random(`cx${i}`) * w + Math.sin(tt * 3 + i) * 30;
        const y = -60 + tt * (330 + random(`cv${i}`) * 260);
        if (y > h + 60) return null;
        const rot = tt * (220 + random(`cr${i}`) * 320);
        const round = i % 4 === 0;
        return (
          <div key={i} style={{
            position: 'absolute', left: x, top: y, width: round ? 24 : 18, height: round ? 24 : 32, borderRadius: round ? '50%' : 4,
            background: colors[i % colors.length], border: `3px solid ${INK}`, transform: `rotate(${rot}deg) scaleX(${Math.cos(rot / 40)})`,
          }} />
        );
      })}
    </>
  );
};

type Cam = { t: number; cx: number; cy: number; w: number };
type ImgPt = { t: number; x: number; y: number };

/**
 * Cartoon laptop showing a still screenshot (public/<src>) instead of the live site.
 * `cam` keyframes give the image point at the screen centre (cx, cy) and the visible image width `w`,
 * all in image pixels; `cursor` / `clicks` are in image pixels too, so the arrow follows the zoom.
 */
export const ShotLaptop: React.FC<{
  x: number; y: number; scale: number; src: string; imgW: number; cam: Cam[]; cursor?: ImgPt[]; clicks?: ImgPt[];
}> = ({ x, y, scale, src, imgW, cam, cursor = [], clicks = [] }) => {
  const frame = useCurrentFrame();
  const { fps } = useVideoConfig();
  const t = frame / fps;
  const vp = VIEWPORT.desktop;
  const bez = 22;
  const sw = vp.w * scale, sh = vp.h * scale;
  const W = sw + bez * 2, H = sh + bez * 2;
  const cx = track(cam, t, (k) => k.cx), cy = track(cam, t, (k) => k.cy), w = track(cam, t, (k) => k.w);
  const k = sw / w;
  const map = (px: number, py: number): [number, number] => [(px - cx) * k + sw / 2, (py - cy) * k + sh / 2];
  const tl: Timeline = {
    duration: 0, cursor, clicks, scroll: [{ t: 0, y: 0 }], popup: { show: 999, hide: 999 },
    lightbox: { open: 999, close: 999 }, hovers: [], swipes: [],
  };
  return (
    <div style={{ position: 'absolute', left: x, top: y, width: W, height: H + 50 }}>
      <div style={{ position: 'absolute', left: 0, top: 0, width: W, height: H, borderRadius: 26, background: '#2a2a2a', border: `7px solid ${INK}` }} />
      <div style={{ position: 'absolute', left: bez, top: bez, width: sw, height: sh, overflow: 'hidden', borderRadius: 6, background: '#f8fafc' }}>
        <Img src={staticFile(src)} style={{ position: 'absolute', left: sw / 2 - cx * k, top: sh / 2 - cy * k, width: imgW * k, maxWidth: 'none' }} />
        {cursor.length > 0 && <ArrowCursor tl={tl} t={t} map={map} />}
      </div>
      {clicks.map((c, i) => <Sfx key={i} at={c.t - 0.02} name="click" volume={0.9} />)}
      <svg width={W + 160} height={60} style={{ position: 'absolute', left: -80, top: H - 6, overflow: 'visible' }}>
        <path d={`M80 0 H${W + 80} L${W + 156} 40 q0 14 -14 14 H18 q-14 0 -14 -14z`} fill="#bdbdbd" stroke={INK} strokeWidth={7} strokeLinejoin="round" />
        <rect x={(W + 160) / 2 - 80} y={6} width={160} height={12} rx={6} fill="#8d8d8d" />
      </svg>
    </div>
  );
};
