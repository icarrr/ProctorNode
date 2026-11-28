import React from 'react';
import { AbsoluteFill, Audio, interpolate, spring, staticFile, useCurrentFrame, useVideoConfig } from 'remotion';
import { linearTiming, TransitionSeries } from '@remotion/transitions';
import { slide } from '@remotion/transitions/slide';
import { fade } from '@remotion/transitions/fade';
import { Desk, Room } from './cartoon/Backgrounds';
import { Bubble } from './cartoon/Bubble';
import { Character, SmallPhone } from './cartoon/Character';
import { CartoonLaptop, CartoonPhone, Confetti, ExamPapers, LabMonitors, ShotLaptop, TerminalCard } from './cartoon/Props';
import { Sfx } from './cartoon/Sfx';
import { BrandCard } from './theme';
import type { Layout, Timeline } from './timeline';
import { BRAND } from './brand';

/**
 * COPY — every line the audience reads (Bahasa Indonesia, casual). Keep bubbles ≤ ~40 chars.
 * Every product claim comes from site/public/index.html:
 *   one screen / watch + lock (hero, Features) · "Runs on your own network · no cloud, no accounts" (eyebrow)
 *   "three steps" (How it works) · Windows, Linux, Chromebook (Platforms) · "Free · one folder, no installer" (hero meta)
 *   terminal lines = the Linux "Run it" commands; the note = "Then open https://localhost:8443".
 */
const COPY = {
  problem: 'Duh, 32 PC, ujian, jaga sendiri…', // scene 1, thought bubble
  found: `Eh, ${BRAND.name}? Apaan nih`, // scene 2
  offer: 'Pantau, kunci, semua dari 1 layar!', // scene 2: what it does
  easy: 'Cuma 3 langkah, tanpa cloud!', // scene 3: how it works
  platforms: 'Windows, Linux, Chromebook, bisa!', // scene 3: platforms
  free: 'Gratis, satu folder. Gas!', // scene 4: download
  run: ['tar -xJf proctornode-*-linux-*.tar.xz', 'cd proctornode-*/ && ./proctornode-console'], // scene 4: terminal (from "Run it")
  runNote: '→ buka https://localhost:8443', // scene 4: "Then open https://localhost:8443"
  blocked: 'Yah, Google-nya diblokir…', // scene 5: student (the client's "Site blocked" page, real screenshot)
  alert: 'Ada alert, langsung kelihatan!', // scene 6: teacher (Screen Wall alert toast, real screenshot)
  payoff: `1 ruangan, 1 layar. Makasih ${BRAND.short}!`, // scene 5
};

export const FPS = 30;
const TR = 15;
const sec = (s: number) => Math.round(s * FPS);
const SCENES = [sec(5), sec(11), sec(11), sec(9), sec(4.5), sec(8), sec(6), sec(4.5)];
export const STORY_FRAMES = SCENES.reduce((a, b) => a + b, 0) - TR * (SCENES.length - 1);
// frame where each transition (into scene i+1) begins
const TRANSITION_STARTS = SCENES.slice(0, -1).map((_, i) => SCENES.slice(0, i + 1).reduce((a, b) => a + b, 0) - TR * (i + 1));

const base = (): Timeline => ({
  duration: 0, cursor: [], clicks: [], scroll: [{ t: 0, y: 0 }],
  popup: { show: 999, hide: 999 }, lightbox: { open: 999, close: 999 }, hovers: [], swipes: [],
});

/** Scroll stop for a section: its top just below the 64 px sticky top bar. */
const stop = (L: Layout, name: string) => Math.max(0, Math.min((L.sections[name] ?? 0) - 72, L.max));

// ---------- page scripts (same keyframe format as the Showcase) ----------
const phoneSearch = (L: Layout): Timeline => {
  const p = stop(L, 'preview');
  const f = stop(L, 'features');
  const f2 = Math.min(f + L.vh * 0.75, L.max);
  return {
    ...base(),
    scroll: [
      { t: 0, y: 0 }, { t: 3.9, y: 0 }, { t: 4.7, y: p }, { t: 5.9, y: p },
      { t: 6.7, y: f }, { t: 7.9, y: f }, { t: 8.7, y: f2 },
    ],
    swipes: [{ from: 3.8, to: 4.6, up: true }, { from: 5.8, to: 6.6, up: true }, { from: 7.8, to: 8.6, up: true }],
  };
};

const laptopBrowse = (L: Layout): Timeline => {
  const rest = { x: L.vw * 0.85, y: L.vh * 0.5 };
  const T = L.targets;
  return {
    ...base(),
    cursor: [
      { t: 0, x: L.vw * 0.6, y: L.vh * 0.75 }, { t: 0.5, x: L.vw * 0.6, y: L.vh * 0.75 },
      { t: 1.3, ...T.heroCta }, { t: 1.9, ...T.heroCta }, { t: 2.5, ...T.ghost }, { t: 3.0, ...T.ghost },
      { t: 3.8, ...rest }, { t: 5.2, ...rest }, { t: 6.0, x: L.vw * 0.5, y: L.vh * 0.55 }, { t: 6.8, x: L.vw * 0.5, y: L.vh * 0.55 },
      { t: 7.6, ...rest },
    ],
    clicks: [{ t: 2.9, ...T.ghost }],
    hovers: [{ target: 'heroCta', from: 1.2, to: 2.0 }, { target: 'ghost', from: 2.4, to: 3.0 }],
    scroll: [
      { t: 0, y: 0 }, { t: 3.0, y: 0 }, { t: 3.8, y: stop(L, 'features') }, { t: 4.4, y: stop(L, 'features') },
      { t: 5.2, y: stop(L, 'how') }, { t: 7.4, y: stop(L, 'how') }, { t: 8.4, y: stop(L, 'platforms') },
    ],
  };
};

const laptopDownload = (L: Layout): Timeline => {
  const T = L.targets;
  const d = stop(L, 'download');
  const dl = T.dlButton ? { x: T.dlButton.x, y: T.dlButton.y - d } : { x: NaN, y: NaN }; // viewport position after scrolling to #download
  const rest = { x: L.vw * 0.82, y: L.vh * 0.6 };
  return {
    ...base(),
    cursor: [
      { t: 0, x: L.vw * 0.6, y: L.vh * 0.6 }, { t: 0.2, x: L.vw * 0.6, y: L.vh * 0.6 },
      { t: 0.9, ...T.navDownload }, { t: 1.3, ...T.navDownload },
      { t: 2.6, ...dl }, { t: 3.1, ...dl }, { t: 3.8, ...rest },
    ],
    clicks: [{ t: 1.1, ...T.navDownload }, { t: 2.9, ...dl }],
    hovers: [{ target: 'navDownload', from: 0.8, to: 1.3 }, { target: 'dlButton', from: 2.5, to: 3.1 }],
    scroll: [
      { t: 0, y: stop(L, 'platforms') }, { t: 1.2, y: stop(L, 'platforms') },
      { t: 2.1, y: d }, { t: 3.1, y: d }, { t: 3.9, y: stop(L, 'run') },
    ],
  };
};

const useT = () => useCurrentFrame() / useVideoConfig().fps;

// ---------- scenes ----------
/**
 * Two layouts, one story: `Story` (1920×1080) and `StoryVertical` (1080×1920, WhatsApp Status /
 * Stories / Reels). Copy, page scripts, timing and sound are shared; each scene picks its
 * positions from `L = P ? portrait : landscape`. Change a scene → update both layouts.
 */
const Portrait = React.createContext(false);
const usePortrait = () => React.useContext(Portrait);

/**
 * Fills the 1080×1920 frame with a 1920×1080 background: scale by `k` (default: fill the height),
 * crop horizontally around `focusX` (background px), shift down by `ty`. `fill` (any CSS
 * background) shows wherever the shifted art does not reach.
 */
const Cover: React.FC<{ focusX: number; ty?: number; k?: number; fill: string; children: React.ReactNode }> = ({ focusX, ty = 0, k = 1920 / 1080, fill, children }) => {
  const tx = Math.min(0, Math.max(1080 - 1920 * k, 540 - focusX * k));
  return (
    <AbsoluteFill style={{ background: fill, overflow: 'hidden' }}>
      <div style={{ position: 'absolute', left: 0, top: 0, width: 1920, height: 1080, transform: `translate(${tx}px, ${ty}px) scale(${k})`, transformOrigin: '0 0' }}>
        {children}
      </div>
    </AbsoluteFill>
  );
};
const Bg: React.FC<{ portrait: boolean; focusX: number; ty?: number; k?: number; fill: string; children: React.ReactNode }> = ({ portrait, children, ...c }) =>
  portrait ? <Cover {...c}>{children}</Cover> : <>{children}</>;

const ROOM_FLOOR = '#d9b98a';
const DESK_WOOD = '#6e4630';
/** Bubble tail y just above the head of a Character standing at `floor` with `scale`. */
const headY = (floor: number, scale: number) => floor - 654 * scale - 20;

/** 1 — the problem: a whole lab of exam PCs and one teacher. */
const Masalah: React.FC = () => {
  const P = usePortrait();
  const t = useT();
  const flutter = interpolate(t, [0.5, 1.0, 3.5, 4.2], [0, 1, 1, 0.3], { extrapolateLeft: 'clamp', extrapolateRight: 'clamp' });
  const L = P
    ? { lab: { x: 90, y: 300, scale: 1.5 }, ch: { x: 540, floor: 1780, scale: 1.1 }, bub: { x: 600, y: headY(1780, 1.1) } }
    : { lab: { x: 120, y: 330, scale: 1.1 }, ch: { x: 1180, floor: 1000, scale: 1 }, bub: { x: 1260, y: 330 } };
  return (
    <AbsoluteFill>
      <Bg portrait={P} focusX={1100} fill={ROOM_FLOOR}><Room /></Bg>
      <LabMonitors x={L.lab.x} y={L.lab.y} scale={L.lab.scale} mode="alert" />
      <Character x={L.ch.x} floor={L.ch.floor} scale={L.ch.scale} poses={[{ t: 0, v: 'stand' }, { t: 0.5, v: 'wallet' }]} moods={[{ t: 0, v: 'worried' }]}
        sweat rightHand={<ExamPapers flutter={flutter} />} />
      <Sfx at={0.5} name="sigh" volume={0.7} />
      <Bubble x={L.bub.x} y={L.bub.y} from={0.9} to={4.7} text={COPY.problem} thought />
    </AbsoluteFill>
  );
};

/** 2 — finds ProctorNode on the phone, swipes from the hero to the preview and Features. */
const CariDiHP: React.FC = () => {
  const P = usePortrait();
  const frame = useCurrentFrame();
  const { fps } = useVideoConfig();
  const up = spring({ frame, fps, config: { damping: 14 } });
  const L = P
    ? { phone: { x: 296, y: 50, scale: 1.2 }, ch: { x: 230, floor: 1900, scale: 0.72 }, bub: { x: 230, y: headY(1900, 0.72) + 40 } }
    : { phone: { x: 1150, y: 108, scale: 0.98 }, ch: { x: 470, floor: 1010, scale: 0.95 }, bub: { x: 470, y: 350 } };
  return (
    <AbsoluteFill>
      <Bg portrait={P} focusX={960} fill={ROOM_FLOOR}><Room dim={0.12} /></Bg>
      <Character x={L.ch.x} floor={L.ch.floor} scale={L.ch.scale}
        poses={[{ t: 0, v: 'holdPhone' }]} moods={[{ t: 0, v: 'curious' }, { t: 5.0, v: 'happy' }]}
        talk={[[0.8, 2.2], [5.0, 6.4]]} rightHand={<SmallPhone />} />
      <Bubble x={L.bub.x} y={L.bub.y} from={0.8} to={3.6} text={COPY.found} />
      <Bubble x={L.bub.x} y={L.bub.y} from={5.0} to={9.6} text={COPY.offer} />
      <div style={{ position: 'absolute', inset: 0, transform: `translateY(${(1 - up) * (P ? 1600 : 900)}px) rotate(${(1 - up) * 8}deg)` }}>
        <CartoonPhone x={L.phone.x} y={L.phone.y} scale={L.phone.scale} script={phoneSearch} hands />
      </div>
    </AbsoluteFill>
  );
};

/** 3 — checks it on the laptop: hero → Features → How it works → Platforms. */
const CekDiLaptop: React.FC = () => {
  const P = usePortrait();
  const L = P
    ? { lap: { x: 28, y: 330, scale: 0.68 }, ch: { x: 540, floor: 1900, scale: 0.95 }, bub: { x: 520, y: headY(1900, 0.95) + 50 } }
    : { lap: { x: 900, y: 200, scale: 0.58 }, ch: { x: 420, floor: 1060, scale: 0.95 }, bub: { x: 420, y: 400 } };
  return (
    <AbsoluteFill>
      <Bg portrait={P} focusX={960} ty={-291} fill={DESK_WOOD}><Desk /></Bg>
      <CartoonLaptop x={L.lap.x} y={L.lap.y} scale={L.lap.scale} script={laptopBrowse} />
      <Character x={L.ch.x} floor={L.ch.floor} scale={L.ch.scale}
        poses={[{ t: 0, v: 'type' }, { t: 4.2, v: 'point' }, { t: 7.8, v: 'stand' }]}
        moods={[{ t: 0, v: 'curious' }, { t: 4.2, v: 'happy' }]}
        talk={[[4.5, 5.8], [8.2, 9.4]]} />
      <Bubble x={L.bub.x} y={L.bub.y} from={4.5} to={7.3} text={COPY.easy} />
      <Bubble x={L.bub.x} y={L.bub.y} from={8.2} to={10.6} text={COPY.platforms} />
    </AbsoluteFill>
  );
};

/** 4 — downloads it: top-bar Download → All downloads → Run it, then the console starts in a terminal. */
const Download: React.FC = () => {
  const P = usePortrait();
  const L = P
    ? { lap: { x: 28, y: 330, scale: 0.68 }, term: { x: 50, y: 660, w: 980 }, ch: { x: 540, floor: 1900, scale: 0.95 }, bub: { x: 520, y: headY(1900, 0.95) + 50, side: 'right' as const } }
    : { lap: { x: 100, y: 150, scale: 0.58 }, term: { x: 150, y: 400, w: 800 }, ch: { x: 1520, floor: 1060, scale: 0.9 }, bub: { x: 1520, y: headY(1060, 0.9), side: 'left' as const } };
  return (
    <AbsoluteFill>
      <Bg portrait={P} focusX={960} ty={-291} fill={DESK_WOOD}><Desk /></Bg>
      <CartoonLaptop x={L.lap.x} y={L.lap.y} scale={L.lap.scale} script={laptopDownload} />
      <TerminalCard x={L.term.x} y={L.term.y} width={L.term.w} from={4.6} step={1.4} lines={COPY.run} note={COPY.runNote} />
      <Character x={L.ch.x} floor={L.ch.floor} scale={L.ch.scale} flip={!P}
        poses={[{ t: 0, v: 'type' }, { t: 4.6, v: 'point' }]}
        moods={[{ t: 0, v: 'curious' }, { t: 1.6, v: 'happy' }]}
        talk={[[1.6, 2.6]]} />
      <Bubble x={L.bub.x} y={L.bub.y} from={1.6} to={4.4} side={L.bub.side} text={COPY.free} />
    </AbsoluteFill>
  );
};

/** The student: a separate person from the teacher (teal hoodie, lighter skin). */
const STUDENT = { top: '#14b8a6', topDark: '#0f766e', tips: '#fde68a', hair: '#5b3a1e', skin: '#e8b48a', skinDark: '#c99368' };

/** Real screenshots in public/shots/ (pixel sizes drive the camera math). */
const SHOT_CLIENT = { src: 'shots/client-blocked.png', w: 2332 };
const SHOT_ADMIN = { src: 'shots/admin-alert.png', w: 2550 };

/** 5 — a student opens Google during the exam: the Chromebook shows "Site blocked". */
const Diblokir: React.FC = () => {
  const P = usePortrait();
  const L = P
    ? { lap: { x: 28, y: 330, scale: 0.68 }, ch: { x: 540, floor: 1900, scale: 0.95 }, bub: { x: 520, y: headY(1900, 0.95) + 50 } }
    : { lap: { x: 900, y: 200, scale: 0.58 }, ch: { x: 420, floor: 1060, scale: 0.95 }, bub: { x: 420, y: 400 } };
  return (
    <AbsoluteFill>
      <Bg portrait={P} focusX={960} ty={-291} fill={DESK_WOOD}><Desk /></Bg>
      <ShotLaptop x={L.lap.x} y={L.lap.y} scale={L.lap.scale} src={SHOT_CLIENT.src} imgW={SHOT_CLIENT.w}
        cam={[{ t: 0, cx: 1166, cy: 721, w: 2332 }, { t: 0.4, cx: 1166, cy: 721, w: 2332 }, { t: 1.4, cx: 1086, cy: 890, w: 1300 }]} />
      <Sfx at={0.6} name="ping" volume={0.7} />
      <Character x={L.ch.x} floor={L.ch.floor} scale={L.ch.scale} look={STUDENT}
        poses={[{ t: 0, v: 'type' }, { t: 1.2, v: 'think' }]} moods={[{ t: 0, v: 'curious' }, { t: 0.9, v: 'worried' }]}
        sweat talk={[[1.3, 2.4]]} />
      <Bubble x={L.bub.x} y={L.bub.y} from={1.3} to={4.2} text={COPY.blocked} />
    </AbsoluteFill>
  );
};

/** 6 — the teacher sees it at once: Screen Wall → chromebook-19 → the alert toast → "Keep blocked". */
const Alert: React.FC = () => {
  const P = usePortrait();
  const L = P
    ? { lap: { x: 28, y: 330, scale: 0.68 }, ch: { x: 540, floor: 1900, scale: 0.95 }, bub: { x: 520, y: headY(1900, 0.95) + 50 } }
    : { lap: { x: 900, y: 200, scale: 0.58 }, ch: { x: 420, floor: 1060, scale: 0.95 }, bub: { x: 420, y: 400 } };
  const keep = { x: 2007, y: 1910 }; // "Keep blocked" in admin-alert.png
  return (
    <AbsoluteFill>
      <Bg portrait={P} focusX={960} ty={-291} fill={DESK_WOOD}><Desk /></Bg>
      <ShotLaptop x={L.lap.x} y={L.lap.y} scale={L.lap.scale} src={SHOT_ADMIN.src} imgW={SHOT_ADMIN.w}
        cam={[
          { t: 0, cx: 1266, cy: 860, w: 2520 }, { t: 1.2, cx: 1266, cy: 860, w: 2520 },
          { t: 2.2, cx: 1524, cy: 1006, w: 1300 }, { t: 2.8, cx: 1524, cy: 1006, w: 1300 },
          { t: 3.6, cx: 1955, cy: 1612, w: 1150 }, // toast; stays inside the shot (its dark border starts at x 2538, y 1979)
        ]}
        cursor={[
          { t: 0, x: 1700, y: 1500 }, { t: 3.6, x: 1700, y: 1600 }, { t: 4.8, ...keep }, { t: 5.6, ...keep }, { t: 6.4, x: 2290, y: 1820 },
        ]}
        clicks={[{ t: 5.4, ...keep }]} />
      <Sfx at={3.5} name="ping" volume={0.8} />
      <Character x={L.ch.x} floor={L.ch.floor} scale={L.ch.scale}
        poses={[{ t: 0, v: 'type' }, { t: 3.8, v: 'point' }, { t: 6.8, v: 'stand' }]}
        moods={[{ t: 0, v: 'curious' }, { t: 3.8, v: 'happy' }]}
        talk={[[3.9, 5.1]]} />
      <Bubble x={L.bub.x} y={L.bub.y} from={3.9} to={7.4} text={COPY.alert} />
    </AbsoluteFill>
  );
};

/** 7 — payoff: every lab screen turns to a check or a lock, confetti. */
const Beres: React.FC = () => {
  const P = usePortrait();
  const L = P
    ? { lab: { x: 90, y: 180, scale: 1.5 }, ch: { x: 600, floor: 1820, scale: 1.0 }, bub: { x: 620, y: headY(1820, 1.0) } }
    : { lab: { x: 120, y: 360, scale: 1.15 }, ch: { x: 1290, floor: 1000, scale: 1 }, bub: { x: 1290, y: 320 } };
  return (
    <AbsoluteFill>
      <Bg portrait={P} focusX={1100} fill={ROOM_FLOOR}><Room /></Bg>
      <LabMonitors x={L.lab.x} y={L.lab.y} scale={L.lab.scale} mode="ok" from={0.3} />
      <Confetti from={0.4} w={P ? 1080 : 1920} h={P ? 1920 : 1080} />
      <Sfx at={0.35} name="tada" volume={0.8} />
      {Array.from({ length: 6 }).map((_, i) => <Sfx key={i} at={0.3 + i * 0.18} name="ping" volume={0.35} />)}
      <Character x={L.ch.x} floor={L.ch.floor} scale={L.ch.scale} poses={[{ t: 0, v: 'stand' }, { t: 0.3, v: 'cheer' }]} moods={[{ t: 0, v: 'happy' }]}
        jump={[0.4, 2.6]} talk={[[0.7, 2.4]]} />
      <Bubble x={L.bub.x} y={L.bub.y} from={0.7} to={5.6} side="left" text={COPY.payoff} />
    </AbsoluteFill>
  );
};

const slideT = () => <TransitionSeries.Transition presentation={slide({ direction: 'from-right' })} timing={linearTiming({ durationInFrames: TR })} />;

export const Story: React.FC<{ portrait?: boolean }> = ({ portrait = false }) => (
  <Portrait.Provider value={portrait}>
  <Audio src={staticFile('audio/music.wav')}
    volume={(f) => 0.3 * interpolate(f, [STORY_FRAMES - 60, STORY_FRAMES - 1], [1, 0], { extrapolateLeft: 'clamp', extrapolateRight: 'clamp' })} />
  {TRANSITION_STARTS.map((f, i) => <Sfx key={i} at={f / FPS} name="whoosh" volume={0.55} />)}
  <TransitionSeries>
    <TransitionSeries.Sequence durationInFrames={SCENES[0]}><Masalah /></TransitionSeries.Sequence>
    {slideT()}
    <TransitionSeries.Sequence durationInFrames={SCENES[1]}><CariDiHP /></TransitionSeries.Sequence>
    {slideT()}
    <TransitionSeries.Sequence durationInFrames={SCENES[2]}><CekDiLaptop /></TransitionSeries.Sequence>
    {slideT()}
    <TransitionSeries.Sequence durationInFrames={SCENES[3]}><Download /></TransitionSeries.Sequence>
    {slideT()}
    <TransitionSeries.Sequence durationInFrames={SCENES[4]}><Diblokir /></TransitionSeries.Sequence>
    {slideT()}
    <TransitionSeries.Sequence durationInFrames={SCENES[5]}><Alert /></TransitionSeries.Sequence>
    {slideT()}
    <TransitionSeries.Sequence durationInFrames={SCENES[6]}><Beres /></TransitionSeries.Sequence>
    <TransitionSeries.Transition presentation={fade()} timing={linearTiming({ durationInFrames: TR })} />
    <TransitionSeries.Sequence durationInFrames={SCENES[7]}><BrandCard tagline={BRAND.tagline} cta={BRAND.cta || undefined} /></TransitionSeries.Sequence>
  </TransitionSeries>
  </Portrait.Provider>
);
