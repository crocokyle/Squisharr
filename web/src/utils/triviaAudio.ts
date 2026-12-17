let audioCtx: AudioContext | null = null;

function getCtx(): AudioContext | null {
  if (typeof window === 'undefined') return null;
  const Ctor = window.AudioContext || (window as unknown as { webkitAudioContext?: typeof AudioContext }).webkitAudioContext;
  if (!Ctor) return null;
  if (!audioCtx) {
    audioCtx = new Ctor();
  }
  if (audioCtx.state === 'suspended') {
    audioCtx.resume().catch(() => {});
  }
  return audioCtx;
}

function playTone(
  freq: number,
  duration: number,
  type: OscillatorType = 'sine',
  gainPeak = 0.12,
  delaySec = 0,
  endFreq?: number,
) {
  const ctx = getCtx();
  if (!ctx) return;
  const now = ctx.currentTime + delaySec;
  const osc = ctx.createOscillator();
  const gain = ctx.createGain();
  osc.type = type;
  osc.frequency.setValueAtTime(freq, now);
  if (endFreq && endFreq > 0) {
    osc.frequency.exponentialRampToValueAtTime(endFreq, now + duration);
  }
  gain.gain.setValueAtTime(0.0001, now);
  gain.gain.exponentialRampToValueAtTime(gainPeak, now + 0.015);
  gain.gain.exponentialRampToValueAtTime(0.0001, now + duration);
  osc.connect(gain);
  gain.connect(ctx.destination);
  osc.start(now);
  osc.stop(now + duration + 0.02);
}

export const triviaAudio = {
  start(muted: boolean) {
    if (muted) return;
    playTone(523.25, 0.09, 'triangle', 0.12, 0);
    playTone(659.25, 0.14, 'triangle', 0.12, 0.08);
  },
  tick(muted: boolean) {
    if (muted) return;
    playTone(880, 0.05, 'sine', 0.05, 0);
  },
  correct(muted: boolean) {
    if (muted) return;
    playTone(523.25, 0.11, 'triangle', 0.13, 0);
    playTone(659.25, 0.11, 'triangle', 0.13, 0.07);
    playTone(783.99, 0.2, 'triangle', 0.15, 0.14);
  },
  wrong(muted: boolean) {
    if (muted) return;
    playTone(240, 0.18, 'sawtooth', 0.07, 0, 175);
    playTone(175, 0.24, 'sawtooth', 0.06, 0.14, 130);
  },
  clap(muted: boolean) {
    if (muted) return;
    // Crisp clapperboard snap synced with the closing clapstick.
    playTone(1150, 0.045, 'square', 0.16, 0.12, 340);
    playTone(290, 0.09, 'triangle', 0.18, 0.13, 110);
  },
  fanfare(muted: boolean) {
    if (muted) return;
    playTone(523.25, 0.12, 'triangle', 0.12, 0);
    playTone(659.25, 0.12, 'triangle', 0.12, 0.09);
    playTone(783.99, 0.12, 'triangle', 0.13, 0.18);
    playTone(1046.5, 0.34, 'triangle', 0.16, 0.27);
  },
};
