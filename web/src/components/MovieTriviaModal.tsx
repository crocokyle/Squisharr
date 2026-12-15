import { useEffect, useRef, useState } from 'react';
import { Check, Clock, Film, Loader2, Lock, Play, RotateCcw, Sparkles, Trophy, Volume2, VolumeX, X } from 'lucide-react';
import { api, TriviaQuestion, TriviaStatus } from '../api';
import { TriviaIcon } from './TriviaIcon';
import { triviaAudio } from '../utils/triviaAudio';

interface MovieTriviaModalProps {
  open: boolean;
  onClose: () => void;
}

interface AnswerRecord {
  question: TriviaQuestion;
  selectedIndex: number | null;
  correct: boolean;
  earnedPoints: number;
}

const QUESTION_SECONDS = 15;

const DIFFICULTIES = [
  {
    id: 'easy' as const,
    label: 'Easy',
    desc: 'Mostly familiar hits, multi-season shows & clear bright frames',
    accent: 'border-emerald-500/40 bg-emerald-500/10 text-emerald-300',
    ring: 'ring-emerald-500/40',
  },
  {
    id: 'medium' as const,
    label: 'Medium',
    desc: 'Balanced mix of mainstream titles and trickier frames',
    accent: 'border-amber-500/40 bg-amber-500/10 text-amber-300',
    ring: 'ring-amber-500/40',
  },
  {
    id: 'hard' as const,
    label: 'Hard',
    desc: 'Dark/abstract frames, classics & deep cuts · Higher points',
    accent: 'border-rose-500/40 bg-rose-500/10 text-rose-300',
    ring: 'ring-rose-500/40',
  },
];

export function MovieTriviaModal({ open, onClose }: MovieTriviaModalProps) {
  const [phase, setPhase] = useState<'setup' | 'playing' | 'finished'>('setup');
  const [difficulty, setDifficulty] = useState<'easy' | 'medium' | 'hard'>('medium');
  const [muted, setMuted] = useState(false);
  const [triviaStatus, setTriviaStatus] = useState<TriviaStatus | null>(null);
  const [loadingStatus, setLoadingStatus] = useState(false);
  const [loading, setLoading] = useState(false);
  const [errMsg, setErrMsg] = useState('');
  const [questions, setQuestions] = useState<TriviaQuestion[]>([]);
  const [totalPossible, setTotalPossible] = useState(0);
  const [currentIdx, setCurrentIdx] = useState(0);
  const [timeLeft, setTimeLeft] = useState(QUESTION_SECONDS);
  const [selectedIdx, setSelectedIdx] = useState<number | null>(null);
  const [revealed, setRevealed] = useState(false);
  const [answers, setAnswers] = useState<AnswerRecord[]>([]);
  const [animatedScore, setAnimatedScore] = useState(0);
  const advanceTimerRef = useRef<number | null>(null);

  const resetToSetup = () => {
    if (advanceTimerRef.current !== null) {
      window.clearTimeout(advanceTimerRef.current);
      advanceTimerRef.current = null;
    }
    setPhase('setup');
    setLoading(false);
    setErrMsg('');
    setQuestions([]);
    setTotalPossible(0);
    setCurrentIdx(0);
    setTimeLeft(QUESTION_SECONDS);
    setSelectedIdx(null);
    setRevealed(false);
    setAnswers([]);
    setAnimatedScore(0);
  };

  const startRound = async (diff: 'easy' | 'medium' | 'hard' = difficulty) => {
    if (advanceTimerRef.current !== null) {
      window.clearTimeout(advanceTimerRef.current);
      advanceTimerRef.current = null;
    }
    triviaAudio.start(muted);
    setPhase('playing');
    setLoading(true);
    setErrMsg('');
    setQuestions([]);
    setTotalPossible(0);
    setCurrentIdx(0);
    setTimeLeft(QUESTION_SECONDS);
    setSelectedIdx(null);
    setRevealed(false);
    setAnswers([]);
    setAnimatedScore(0);
    try {
      const res = await api.getTriviaRound(diff);
      if (res.unlocked === false) {
        setTriviaStatus({
          unlocked: false,
          ready_count: res.ready_count ?? 0,
          required_count: res.required_count ?? 10,
        });
        setPhase('setup');
      } else if (!res.questions || res.questions.length === 0) {
        setErrMsg('Not enough completed video jobs with preview screenshots yet.');
      } else {
        setQuestions(res.questions);
        setTotalPossible(res.total_possible_points);
      }
    } catch (err) {
      setErrMsg(err instanceof Error ? err.message : 'Failed to load trivia round');
    } finally {
      setLoading(false);
    }
  };

  useEffect(() => {
    if (!open) return;
    let cancelled = false;
    const fetchStatus = async (initial: boolean) => {
      if (initial) setLoadingStatus(true);
      try {
        const st = await api.getTriviaStatus();
        if (!cancelled) setTriviaStatus(st);
      } catch {
        // ignore transient errors
      } finally {
        if (!cancelled && initial) setLoadingStatus(false);
      }
    };
    void fetchStatus(true);
    const timer = window.setInterval(() => {
      if (phase === 'setup') void fetchStatus(false);
    }, 3000);
    return () => {
      cancelled = true;
      window.clearInterval(timer);
    };
  }, [open, phase]);

  useEffect(() => {
    if (open) {
      resetToSetup();
    } else if (advanceTimerRef.current !== null) {
      window.clearTimeout(advanceTimerRef.current);
      advanceTimerRef.current = null;
    }
    return () => {
      if (advanceTimerRef.current !== null) {
        window.clearTimeout(advanceTimerRef.current);
        advanceTimerRef.current = null;
      }
    };
  }, [open]);

  const currentQ = questions[currentIdx];

  const handleReveal = (choiceIdx: number | null) => {
    if (!currentQ || revealed) return;
    setSelectedIdx(choiceIdx);
    setRevealed(true);
    const isCorrect = choiceIdx !== null && choiceIdx === currentQ.correct_index;
    const earned = isCorrect ? currentQ.points : 0;
    if (isCorrect) {
      triviaAudio.correct(muted);
    } else {
      triviaAudio.wrong(muted);
    }
    setAnswers((prev) => [
      ...prev,
      {
        question: currentQ,
        selectedIndex: choiceIdx,
        correct: isCorrect,
        earnedPoints: earned,
      },
    ]);

    advanceTimerRef.current = window.setTimeout(() => {
      if (currentIdx + 1 >= questions.length) {
        setPhase('finished');
        triviaAudio.fanfare(muted);
      } else {
        setCurrentIdx((idx) => idx + 1);
        setTimeLeft(QUESTION_SECONDS);
        setSelectedIdx(null);
        setRevealed(false);
      }
    }, 1350);
  };

  useEffect(() => {
    if (!open || phase !== 'playing' || loading || revealed || !currentQ) return;
    const id = window.setInterval(() => {
      setTimeLeft((prev) => {
        if (prev <= 1) {
          window.clearInterval(id);
          handleReveal(null);
          return 0;
        }
        const next = prev - 1;
        if (next <= 5) {
          triviaAudio.tick(muted);
        }
        return next;
      });
    }, 1000);
    return () => window.clearInterval(id);
  }, [open, phase, loading, revealed, currentIdx, currentQ, muted]);

  const finalScore = answers.reduce((sum, a) => sum + a.earnedPoints, 0);

  useEffect(() => {
    if (phase !== 'finished') return;
    let raf = 0;
    const start = performance.now();
    const duration = 1200;
    const step = (now: number) => {
      const t = Math.min(1, (now - start) / duration);
      const eased = 1 - Math.pow(1 - t, 3);
      setAnimatedScore(Math.round(finalScore * eased));
      if (t < 1) {
        raf = requestAnimationFrame(step);
      }
    };
    raf = requestAnimationFrame(step);
    return () => cancelAnimationFrame(raf);
  }, [phase, finalScore]);

  if (!open) return null;

  const difficultyBadge = (diff: string) => {
    if (diff === 'hard') return 'border-rose-500/40 bg-rose-500/15 text-rose-300';
    if (diff === 'easy') return 'border-emerald-500/40 bg-emerald-500/15 text-emerald-300';
    return 'border-amber-500/40 bg-amber-500/15 text-amber-300';
  };

  return (
    <div
      onClick={(e) => {
        if (e.target === e.currentTarget) onClose();
      }}
      className="fixed inset-0 z-50 flex items-center justify-center overflow-y-auto bg-black/80 p-4 backdrop-blur-sm"
      role="dialog"
      aria-modal="true"
      aria-label="Frame Trivia"
    >
      <div className="w-full max-w-4xl rounded-2xl border border-neutral-800 bg-neutral-950 p-6 shadow-2xl">
        <div className="mb-4 flex items-center justify-between gap-3">
          <div className="flex items-center gap-2.5">
            <div className="rounded-xl bg-purple-500/15 p-1.5">
              <TriviaIcon className="h-6 w-6" />
            </div>
            <div>
              <h2 className="text-base font-semibold text-white">Frame Trivia</h2>
              <p className="text-xs text-neutral-400">Guess the title from your transcoded frame screenshots</p>
            </div>
          </div>
          <div className="flex items-center gap-1.5">
            <button
              type="button"
              onClick={() => setMuted((m) => !m)}
              aria-label={muted ? 'Unmute sound effects' : 'Mute sound effects'}
              title={muted ? 'Unmute sound effects' : 'Mute sound effects'}
              className="rounded-lg p-1.5 text-neutral-400 hover:bg-neutral-900 hover:text-white"
            >
              {muted ? <VolumeX className="h-4 w-4" /> : <Volume2 className="h-4 w-4" />}
            </button>
            <button
              type="button"
              onClick={onClose}
              aria-label="Close Frame Trivia"
              className="rounded-lg p-1.5 text-neutral-400 hover:bg-neutral-900 hover:text-white"
            >
              <X className="h-4 w-4" />
            </button>
          </div>
        </div>

        {phase === 'setup' && (
          <div className="space-y-5 py-2">
            {loadingStatus && !triviaStatus ? (
              <div className="flex h-48 flex-col items-center justify-center gap-2 text-xs text-neutral-400">
                <Loader2 className="h-5 w-5 animate-spin text-purple-400" />
                <span>Checking your film reel...</span>
              </div>
            ) : triviaStatus && !triviaStatus.unlocked ? (
              <div className="space-y-4">
                <div className="rounded-xl border border-purple-500/30 bg-purple-500/10 p-5 text-center space-y-3">
                  <div className="mx-auto flex h-11 w-11 items-center justify-center rounded-full border border-purple-400/40 bg-purple-500/20 text-purple-200">
                    <Lock className="h-5 w-5" />
                  </div>
                  <div className="space-y-1">
                    <h3 className="text-sm font-semibold text-white">
                      Frame Trivia Locked — Building Your Reel
                    </h3>
                    <p className="text-xs text-neutral-300">
                      {triviaStatus.ready_count === 0
                        ? 'Your projector is cold! Squish 10 unique movies or shows with screenshots to load the trivia reel.'
                        : triviaStatus.ready_count <= 3
                          ? `Warming up the bulb — ${triviaStatus.required_count - triviaStatus.ready_count} more squished titles with screenshots to unlock!`
                          : triviaStatus.ready_count <= 6
                            ? `Halfway through the trailers! ${triviaStatus.required_count - triviaStatus.ready_count} more to go.`
                            : `Popcorn's almost ready — just ${triviaStatus.required_count - triviaStatus.ready_count} more!`}
                    </p>
                  </div>

                  <div className="mx-auto max-w-md space-y-2 pt-1">
                    <div className="grid grid-cols-10 gap-1.5">
                      {Array.from({ length: triviaStatus.required_count }, (_, idx) => {
                        const filled = idx < triviaStatus.ready_count;
                        const nextSlot = idx === triviaStatus.ready_count;
                        return (
                          <div
                            key={idx}
                            className={`flex h-9 items-center justify-center rounded-md border text-[10px] font-mono transition-all ${
                              filled
                                ? 'border-emerald-400/50 bg-emerald-500/20 text-emerald-300'
                                : nextSlot
                                  ? 'animate-pulse border-purple-400/60 bg-purple-500/15 text-purple-300'
                                  : 'border-neutral-800 bg-black/50 text-neutral-600'
                            }`}
                            title={filled ? `Frame ${idx + 1} ready` : `Frame ${idx + 1} locked`}
                          >
                            {filled ? <Check className="h-3.5 w-3.5" /> : <Film className="h-3 w-3 opacity-60" />}
                          </div>
                        );
                      })}
                    </div>
                    <div className="flex items-center justify-between text-[11px] text-neutral-400">
                      <span>Reel Progress</span>
                      <span className="font-mono font-semibold text-purple-200">
                        {triviaStatus.ready_count} / {triviaStatus.required_count} unlocked
                      </span>
                    </div>
                  </div>
                </div>

                <div className="grid grid-cols-1 gap-3 opacity-45 pointer-events-none sm:grid-cols-3">
                  {DIFFICULTIES.map((d) => (
                    <div key={d.id} className="rounded-xl border border-neutral-800 bg-black/60 p-4 text-left text-neutral-400">
                      <div className="text-sm font-semibold">{d.label}</div>
                      <p className="mt-1 text-xs leading-relaxed text-neutral-500">{d.desc}</p>
                    </div>
                  ))}
                </div>

                <div className="flex justify-center pt-1">
                  <button
                    type="button"
                    disabled
                    className="inline-flex cursor-not-allowed items-center gap-2 rounded-xl border border-neutral-800 bg-neutral-900 px-6 py-2.5 text-sm font-semibold text-neutral-500"
                  >
                    <Lock className="h-4 w-4" />
                    Unlock at {triviaStatus.required_count} Screenshots ({triviaStatus.ready_count}/{triviaStatus.required_count})
                  </button>
                </div>
              </div>
            ) : (
              <>
                <div className="text-center space-y-1">
                  <h3 className="text-sm font-semibold text-white">Choose Your Difficulty</h3>
                  <p className="text-xs text-neutral-400">
                    10 screenshots · 15 seconds per question · Obscurity &amp; visual detail set each question&apos;s points
                  </p>
                </div>
                <div className="grid grid-cols-1 gap-3 sm:grid-cols-3">
                  {DIFFICULTIES.map((d) => {
                    const active = difficulty === d.id;
                    return (
                      <button
                        key={d.id}
                        type="button"
                        onClick={() => setDifficulty(d.id)}
                        className={`rounded-xl border p-4 text-left transition-all ${
                          active
                            ? `${d.accent} ring-2 ${d.ring}`
                            : 'border-neutral-800 bg-black/60 text-neutral-300 hover:border-neutral-700 hover:bg-neutral-900/60'
                        }`}
                      >
                        <div className="text-sm font-semibold">{d.label}</div>
                        <p className="mt-1 text-xs leading-relaxed text-neutral-400">{d.desc}</p>
                      </button>
                    );
                  })}
                </div>
                <div className="flex justify-center pt-1">
                  <button
                    type="button"
                    onClick={() => startRound(difficulty)}
                    className="inline-flex items-center gap-2 rounded-xl bg-purple-600 px-6 py-2.5 text-sm font-semibold text-white shadow-lg transition-colors hover:bg-purple-500"
                  >
                    <Play className="h-4 w-4 fill-current" />
                    Start Game
                  </button>
                </div>
              </>
            )}
          </div>
        )}

        {phase === 'playing' && loading && (
          <div className="flex h-80 flex-col items-center justify-center gap-3 text-xs text-neutral-400">
            <Loader2 className="h-6 w-6 animate-spin text-purple-400" />
            <span>Picking 10 screenshots from your completed jobs...</span>
          </div>
        )}

        {phase === 'playing' && !loading && errMsg && (
          <div className="rounded-xl border border-neutral-800 bg-black/60 p-6 text-center space-y-3">
            <p className="text-sm text-neutral-300">{errMsg}</p>
            <button
              type="button"
              onClick={resetToSetup}
              className="rounded-lg border border-neutral-700 px-4 py-1.5 text-xs text-neutral-300 hover:bg-neutral-900"
            >
              Back
            </button>
          </div>
        )}

        {phase === 'playing' && !loading && !errMsg && currentQ && (
          <div className="space-y-4">
            <div className="flex flex-wrap items-center justify-between gap-3 text-xs">
              <div className="flex items-center gap-2">
                <span className="rounded-lg border border-neutral-800 bg-black px-2.5 py-1 font-mono text-neutral-200">
                  Question {currentIdx + 1} / {questions.length}
                </span>
                <span className={`rounded-lg border px-2.5 py-1 font-medium capitalize ${difficultyBadge(currentQ.difficulty)}`}>
                  {currentQ.difficulty} · {currentQ.points} pts
                </span>
                <span className="rounded-lg border border-neutral-800 bg-neutral-900/70 px-2 py-1 text-neutral-400">
                  {currentQ.kind}
                </span>
              </div>
              <div className="flex items-center gap-3">
                <span className="font-mono text-neutral-300">
                  Score: <span className="font-semibold text-white">{finalScore}</span>
                </span>
                <span
                  className={`inline-flex items-center gap-1 rounded-lg border px-2.5 py-1 font-mono font-semibold ${
                    timeLeft <= 4
                      ? 'border-rose-500/50 bg-rose-500/15 text-rose-300'
                      : timeLeft <= 8
                        ? 'border-amber-500/50 bg-amber-500/15 text-amber-300'
                        : 'border-sky-500/40 bg-sky-500/15 text-sky-300'
                  }`}
                >
                  <Clock className="h-3.5 w-3.5" />
                  {timeLeft}s
                </span>
              </div>
            </div>

            <div className="h-1.5 w-full overflow-hidden rounded-full bg-neutral-900">
              <div
                className={`h-full transition-all duration-1000 ease-linear ${
                  timeLeft <= 4 ? 'bg-rose-500' : timeLeft <= 8 ? 'bg-amber-400' : 'bg-sky-400'
                }`}
                style={{ width: `${(timeLeft / QUESTION_SECONDS) * 100}%` }}
              />
            </div>

            <div className="flex items-center justify-center overflow-hidden rounded-xl border border-neutral-800 bg-black">
              <img
                src={currentQ.image_url}
                alt={`Trivia frame ${currentIdx + 1}`}
                className="max-h-[400px] w-full object-contain select-none"
              />
            </div>

            <div className="grid grid-cols-1 gap-2.5 sm:grid-cols-2">
              {currentQ.options.map((opt, idx) => {
                const isCorrectOpt = idx === currentQ.correct_index;
                const isSelected = idx === selectedIdx;
                let cls = 'border-neutral-800 bg-black/80 text-neutral-200 hover:border-neutral-600 hover:bg-neutral-900';
                if (revealed) {
                  if (isCorrectOpt) {
                    cls = 'border-emerald-500 bg-emerald-500/20 text-emerald-200';
                  } else if (isSelected) {
                    cls = 'border-rose-500 bg-rose-500/20 text-rose-200';
                  } else {
                    cls = 'border-neutral-900 bg-black/40 text-neutral-500';
                  }
                }
                return (
                  <button
                    key={`${currentIdx}-${idx}`}
                    type="button"
                    disabled={revealed}
                    onClick={() => handleReveal(idx)}
                    className={`flex items-center justify-between rounded-xl border px-4 py-3 text-left text-sm font-medium transition-colors ${cls}`}
                  >
                    <span className="truncate">{opt}</span>
                    {revealed && isCorrectOpt && (
                      <span className="ml-2 shrink-0 text-xs font-mono text-emerald-300">+{currentQ.points}</span>
                    )}
                  </button>
                );
              })}
            </div>
          </div>
        )}

        {phase === 'finished' && !loading && !errMsg && (
          <div className="space-y-5">
            <div className="flex flex-col items-center justify-center rounded-2xl border border-purple-500/30 bg-gradient-to-b from-purple-500/10 to-black p-6 text-center">
              <Trophy className="mb-2 h-10 w-10 text-amber-400" />
              <div className="text-xs font-medium uppercase tracking-wider text-neutral-400">Final Score</div>
              <div className="mt-1 flex items-baseline gap-2 font-mono">
                <span className="text-5xl font-bold text-white">{animatedScore}</span>
                <span className="text-lg text-neutral-400">/ {totalPossible} pts</span>
              </div>
              <div className="mt-2 inline-flex items-center gap-1.5 text-xs text-neutral-300">
                <Sparkles className="h-3.5 w-3.5 text-purple-400" />
                {answers.filter((a) => a.correct).length} of {answers.length} correct
              </div>
            </div>

            <div className="max-h-60 space-y-1.5 overflow-y-auto pr-1">
              {answers.map((a, idx) => (
                <div
                  key={`${a.question.job_id}-${idx}`}
                  className="flex items-center justify-between gap-3 rounded-lg border border-neutral-800/80 bg-black/60 px-3 py-2 text-xs"
                >
                  <div className="flex min-w-0 items-center gap-2.5">
                    <span className="font-mono text-neutral-500">#{idx + 1}</span>
                    <span className="truncate font-medium text-neutral-200">{a.question.title}</span>
                    <span className={`rounded border px-1.5 py-0.5 text-[10px] capitalize ${difficultyBadge(a.question.difficulty)}`}>
                      {a.question.difficulty}
                    </span>
                  </div>
                  <span className={`shrink-0 font-mono font-semibold ${a.correct ? 'text-emerald-400' : 'text-rose-400'}`}>
                    {a.correct ? `+${a.earnedPoints}` : `0 / ${a.question.points}`}
                  </span>
                </div>
              ))}
            </div>

            <div className="flex items-center justify-end gap-2">
              <button
                type="button"
                onClick={resetToSetup}
                className="rounded-lg border border-neutral-800 px-4 py-2 text-xs text-neutral-300 hover:bg-neutral-900"
              >
                Change Difficulty
              </button>
              <button
                type="button"
                onClick={() => startRound(difficulty)}
                className="inline-flex items-center gap-1.5 rounded-lg bg-purple-600 px-4 py-2 text-xs font-semibold text-white hover:bg-purple-500"
              >
                <RotateCcw className="h-3.5 w-3.5" />
                Play Again
              </button>
            </div>
          </div>
        )}
      </div>
    </div>
  );
}
