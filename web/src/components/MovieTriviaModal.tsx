import { useEffect, useRef, useState } from 'react';
import { Check, Clapperboard, Clock, Film, Flame, Loader2, Lock, Play, RotateCcw, Sparkles, Trophy, Volume2, VolumeX, X } from 'lucide-react';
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

interface StrikeClapperInfo {
  strikeNum: number;
  score: number;
  highScore: number;
  correctCount: number;
  missedTitle: string;
  isGameOver: boolean;
}

const QUESTION_SECONDS = 15;
const MAX_STRIKES = 3;

const GAME_MODES = [
  {
    id: 'high_score' as const,
    label: 'High Score',
    desc: 'Play until 3 strikes or you run out of frames · Beat your all-time high score',
    accent: 'border-rose-500/40 bg-rose-500/10 text-rose-200',
    ring: 'ring-rose-500/40',
    badge: 'Default',
  },
  {
    id: 'classic' as const,
    label: 'Classic 10',
    desc: '10 screenshots · 15s per frame · Score as high as you can',
    accent: 'border-purple-500/40 bg-purple-500/10 text-purple-200',
    ring: 'ring-purple-500/40',
    badge: '',
  },
];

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
  const [gameMode, setGameMode] = useState<'high_score' | 'classic'>('high_score');
  const [difficulty, setDifficulty] = useState<'easy' | 'medium' | 'hard'>('medium');
  const [muted, setMuted] = useState(false);
  const [triviaStatus, setTriviaStatus] = useState<TriviaStatus | null>(null);
  const [highScore, setHighScore] = useState(0);
  const [isNewRecord, setIsNewRecord] = useState(false);
  const [loadingStatus, setLoadingStatus] = useState(false);
  const [loading, setLoading] = useState(false);
  const [errMsg, setErrMsg] = useState('');
  const [questions, setQuestions] = useState<TriviaQuestion[]>([]);
  const [totalPossible, setTotalPossible] = useState(0);
  const [currentIdx, setCurrentIdx] = useState(0);
  const [timeLeft, setTimeLeft] = useState(QUESTION_SECONDS);
  const [selectedIdx, setSelectedIdx] = useState<number | null>(null);
  const [revealed, setRevealed] = useState(false);
  const [imageReady, setImageReady] = useState(false);
  const [imageFailed, setImageFailed] = useState(false);
  const [answers, setAnswers] = useState<AnswerRecord[]>([]);
  const [strikes, setStrikes] = useState(0);
  const [strikeClapper, setStrikeClapper] = useState<StrikeClapperInfo | null>(null);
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
    setStrikes(0);
    setStrikeClapper(null);
    setIsNewRecord(false);
    setAnimatedScore(0);
  };

  const finishGame = (finalPts: number, mode: 'high_score' | 'classic', diff: 'easy' | 'medium' | 'hard') => {
    setStrikeClapper(null);
    setPhase('finished');
    triviaAudio.fanfare(muted);
    if (mode === 'high_score') {
      api.submitTriviaHighScore(finalPts, diff)
        .then((res) => {
          setHighScore(res.high_score);
          setIsNewRecord(res.is_new_record);
        })
        .catch(() => {});
    }
  };

  const startRound = async (
    diff: 'easy' | 'medium' | 'hard' = difficulty,
    mode: 'high_score' | 'classic' = gameMode,
  ) => {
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
    setStrikes(0);
    setStrikeClapper(null);
    setIsNewRecord(false);
    setAnimatedScore(0);
    try {
      const res = await api.getTriviaRound(diff, mode);
      if (res.unlocked === false) {
        setTriviaStatus({
          unlocked: false,
          ready_count: res.ready_count ?? 0,
          required_count: res.required_count ?? 10,
          high_score: highScore,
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
        if (!cancelled) {
          setTriviaStatus(st);
          if (typeof st.high_score === 'number') {
            setHighScore(st.high_score);
          }
        }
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

  useEffect(() => {
    setImageReady(false);
    setImageFailed(false);
    const nextQ = questions[currentIdx + 1];
    if (nextQ?.image_url) {
      const img = new Image();
      img.src = nextQ.image_url;
    }
  }, [currentIdx, currentQ?.job_id, questions]);

  const handleReveal = (choiceIdx: number | null) => {
    if (!currentQ || revealed) return;
    setSelectedIdx(choiceIdx);
    setRevealed(true);
    const isCorrect = choiceIdx !== null && choiceIdx === currentQ.correct_index;
    const earned = isCorrect ? currentQ.points : 0;
    const nextAnswers = [
      ...answers,
      {
        question: currentQ,
        selectedIndex: choiceIdx,
        correct: isCorrect,
        earnedPoints: earned,
      },
    ];
    const nextScore = nextAnswers.reduce((sum, a) => sum + a.earnedPoints, 0);
    const nextCorrectCount = nextAnswers.filter((a) => a.correct).length;
    setAnswers(nextAnswers);

    if (isCorrect) {
      triviaAudio.correct(muted);
      advanceTimerRef.current = window.setTimeout(() => {
        if (currentIdx + 1 >= questions.length) {
          finishGame(nextScore, gameMode, difficulty);
        } else {
          setCurrentIdx((idx) => idx + 1);
          setTimeLeft(QUESTION_SECONDS);
          setSelectedIdx(null);
          setRevealed(false);
        }
      }, 1350);
      return;
    }

    if (gameMode === 'high_score') {
      const nextStrikes = strikes + 1;
      const isOutOfFrames = currentIdx + 1 >= questions.length;
      const isGameOver = nextStrikes >= MAX_STRIKES || isOutOfFrames;
      setStrikes(nextStrikes);
      triviaAudio.wrong(muted);
      triviaAudio.clap(muted);
      setStrikeClapper({
        strikeNum: nextStrikes,
        score: nextScore,
        highScore: Math.max(highScore, nextScore),
        correctCount: nextCorrectCount,
        missedTitle: currentQ.title,
        isGameOver,
      });

      advanceTimerRef.current = window.setTimeout(() => {
        setStrikeClapper(null);
        if (isGameOver) {
          finishGame(nextScore, gameMode, difficulty);
        } else {
          setCurrentIdx((idx) => idx + 1);
          setTimeLeft(QUESTION_SECONDS);
          setSelectedIdx(null);
          setRevealed(false);
        }
      }, 2100);
      return;
    }

    triviaAudio.wrong(muted);
    advanceTimerRef.current = window.setTimeout(() => {
      if (currentIdx + 1 >= questions.length) {
        finishGame(nextScore, gameMode, difficulty);
      } else {
        setCurrentIdx((idx) => idx + 1);
        setTimeLeft(QUESTION_SECONDS);
        setSelectedIdx(null);
        setRevealed(false);
      }
    }, 1350);
  };

  useEffect(() => {
    if (!open || phase !== 'playing' || loading || revealed || !currentQ || !imageReady) return;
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
                      {`Run more jobs to unlock! ${triviaStatus.required_count - triviaStatus.ready_count} more to go.`}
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
                    Unlock at {triviaStatus.required_count} Completed Jobs ({triviaStatus.ready_count}/{triviaStatus.required_count})
                  </button>
                </div>
              </div>
            ) : (
              <>
                <div className="space-y-2">
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <div>
                      <h3 className="text-sm font-semibold text-white">1. Choose Your Mode</h3>
                      <p className="text-xs text-neutral-400">
                        Pick High Score survival or a classic 10-frame round
                      </p>
                    </div>
                    <div className="inline-flex items-center gap-1.5 rounded-lg border border-amber-500/30 bg-amber-500/10 px-2.5 py-1 text-xs font-mono text-amber-300">
                      <Trophy className="h-3.5 w-3.5" />
                      High Score: <span className="font-bold text-white">{highScore}</span> pts
                    </div>
                  </div>
                  <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                    {GAME_MODES.map((m) => {
                      const active = gameMode === m.id;
                      return (
                        <button
                          key={m.id}
                          type="button"
                          onClick={() => setGameMode(m.id)}
                          className={`rounded-xl border p-4 text-left transition-all ${
                            active
                              ? `${m.accent} ring-2 ${m.ring}`
                              : 'border-neutral-800 bg-black/60 text-neutral-300 hover:border-neutral-700 hover:bg-neutral-900/60'
                          }`}
                        >
                          <div className="flex items-center justify-between gap-2">
                            <span className="flex items-center gap-1.5 text-sm font-semibold">
                              {m.id === 'high_score' ? <Flame className="h-4 w-4 text-rose-400" /> : <Film className="h-4 w-4 text-purple-400" />}
                              {m.label}
                            </span>
                            {m.badge && (
                              <span className="rounded-full border border-rose-400/40 bg-rose-500/20 px-2 py-0.5 text-[10px] font-semibold uppercase tracking-wide text-rose-200">
                                {m.badge}
                              </span>
                            )}
                          </div>
                          <p className="mt-1 text-xs leading-relaxed text-neutral-400">{m.desc}</p>
                        </button>
                      );
                    })}
                  </div>
                </div>

                <div className="space-y-2">
                  <div>
                    <h3 className="text-sm font-semibold text-white">2. Choose Your Difficulty</h3>
                    <p className="text-xs text-neutral-400">
                      {gameMode === 'high_score'
                        ? '3 strikes and you are out · 15 seconds per frame · Runs until 3 strikes or all frames are guessed'
                        : '10 screenshots · 15 seconds per question · Obscurity & visual detail set each question\'s points'}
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
                </div>
                <div className="flex justify-center pt-1">
                  <button
                    type="button"
                    onClick={() => startRound(difficulty, gameMode)}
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
            <span>
              {gameMode === 'high_score'
                ? 'Loading all available frames for High Score mode...'
                : 'Picking 10 screenshots from your completed jobs...'}
            </span>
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
                  {gameMode === 'high_score' ? `Frame ${currentIdx + 1} / ${questions.length}` : `Question ${currentIdx + 1} / ${questions.length}`}
                </span>
                <span className={`rounded-lg border px-2.5 py-1 font-medium capitalize ${difficultyBadge(currentQ.difficulty)}`}>
                  {currentQ.difficulty} · {currentQ.points} pts
                </span>
                <span className="rounded-lg border border-neutral-800 bg-neutral-900/70 px-2 py-1 text-neutral-400">
                  {currentQ.kind}
                </span>
              </div>
              <div className="flex items-center gap-3">
                {gameMode === 'high_score' && (
                  <div className="flex items-center gap-1 rounded-lg border border-rose-500/30 bg-rose-500/10 px-2 py-1" title={`${strikes} of ${MAX_STRIKES} strikes`}>
                    {Array.from({ length: MAX_STRIKES }, (_, idx) => {
                      const hit = idx < strikes;
                      return (
                        <Clapperboard
                          key={idx}
                          className={`h-3.5 w-3.5 transition-all ${hit ? 'scale-110 text-rose-500' : 'text-neutral-600'}`}
                        />
                      );
                    })}
                    <span className="ml-1 font-mono text-[11px] font-semibold text-rose-300">
                      {strikes}/{MAX_STRIKES}
                    </span>
                  </div>
                )}
                <span className="font-mono text-neutral-300">
                  Score: <span className="font-semibold text-white">{finalScore}</span>
                </span>
                {gameMode === 'high_score' && (
                  <span className="hidden font-mono text-amber-300 sm:inline">
                    Best: <span className="font-semibold">{Math.max(highScore, finalScore)}</span>
                  </span>
                )}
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

            <div className="relative flex min-h-[260px] items-center justify-center overflow-hidden rounded-xl border border-neutral-800 bg-black">
              {!imageReady && !imageFailed && (
                <div className="absolute inset-0 flex flex-col items-center justify-center gap-2 bg-black/90 text-xs text-neutral-400">
                  <Loader2 className="h-5 w-5 animate-spin text-purple-400" />
                  <span>Loading frame...</span>
                </div>
              )}
              {imageFailed ? (
                <div className="flex flex-col items-center justify-center gap-2 p-8 text-xs text-neutral-400">
                  <span>Frame screenshot could not be loaded.</span>
                  <button
                    type="button"
                    onClick={() => {
                      if (currentIdx + 1 >= questions.length) {
                        finishGame(finalScore, gameMode, difficulty);
                      } else {
                        setCurrentIdx((idx) => idx + 1);
                        setTimeLeft(QUESTION_SECONDS);
                        setSelectedIdx(null);
                        setRevealed(false);
                      }
                    }}
                    className="rounded-lg border border-neutral-700 bg-neutral-900 px-3 py-1.5 text-neutral-200 hover:bg-neutral-800"
                  >
                    Skip Frame
                  </button>
                </div>
              ) : (
                <img
                  key={currentQ.job_id}
                  src={currentQ.image_url}
                  alt={`Trivia frame ${currentIdx + 1}`}
                  onLoad={() => setImageReady(true)}
                  onError={() => {
                    setImageFailed(true);
                    setImageReady(false);
                  }}
                  className={`max-h-[400px] w-full object-contain select-none transition-opacity duration-150 ${
                    imageReady ? 'opacity-100' : 'opacity-0'
                  }`}
                />
              )}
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
              {gameMode === 'high_score' && isNewRecord && finalScore > 0 && (
                <div className="mb-1 rounded-full border border-amber-400/50 bg-amber-500/20 px-3 py-0.5 text-[11px] font-bold uppercase tracking-wider text-amber-300">
                  New High Score!
                </div>
              )}
              <div className="text-xs font-medium uppercase tracking-wider text-neutral-400">
                {gameMode === 'high_score'
                  ? strikes >= MAX_STRIKES
                    ? 'Game Over — 3 Strikes'
                    : 'All Frames Cleared!'
                  : 'Final Score'}
              </div>
              <div className="mt-1 flex items-baseline gap-2 font-mono">
                <span className="text-5xl font-bold text-white">{animatedScore}</span>
                <span className="text-lg text-neutral-400">
                  {gameMode === 'high_score' ? 'pts' : `/ ${totalPossible} pts`}
                </span>
              </div>
              <div className="mt-2 flex flex-wrap items-center justify-center gap-3 text-xs text-neutral-300">
                <span className="inline-flex items-center gap-1.5">
                  <Sparkles className="h-3.5 w-3.5 text-purple-400" />
                  {answers.filter((a) => a.correct).length} of {answers.length} correct
                </span>
                {gameMode === 'high_score' && (
                  <span className="inline-flex items-center gap-1 font-mono text-amber-300">
                    <Trophy className="h-3.5 w-3.5" />
                    High Score: {Math.max(highScore, finalScore)} pts
                  </span>
                )}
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
                Change Mode / Difficulty
              </button>
              <button
                type="button"
                onClick={() => startRound(difficulty, gameMode)}
                className="inline-flex items-center gap-1.5 rounded-lg bg-purple-600 px-4 py-2 text-xs font-semibold text-white hover:bg-purple-500"
              >
                <RotateCcw className="h-3.5 w-3.5" />
                Play Again
              </button>
            </div>
          </div>
        )}
      </div>

      {strikeClapper && (
        <div
          className="fixed inset-0 z-[60] flex items-center justify-center bg-black/75 p-4 backdrop-blur-sm"
          role="alertdialog"
          aria-label={`Strike ${strikeClapper.strikeNum} of ${MAX_STRIKES}`}
        >
          <style>{`
            @keyframes clapperSnap {
              0% { transform: rotate(-28deg); }
              22% { transform: rotate(0deg); }
              32% { transform: rotate(-6deg); }
              42% { transform: rotate(0deg); }
              100% { transform: rotate(0deg); }
            }
            @keyframes clapperPop {
              0% { opacity: 0; transform: scale(0.84) rotate(-2deg); }
              18% { opacity: 1; transform: scale(1.03) rotate(0deg); }
              100% { opacity: 1; transform: scale(1) rotate(0deg); }
            }
          `}</style>
          <div
            className="w-full max-w-md select-none"
            style={{ animation: 'clapperPop 0.35s cubic-bezier(0.22, 1, 0.36, 1) forwards' }}
          >
            {/* Hinged top clapstick */}
            <div
              className="h-8 w-full origin-bottom-left rounded-t-xl border-2 border-red-400 shadow-lg"
              style={{
                background: 'repeating-linear-gradient(135deg, #dc2626 0 18px, #171717 18px 36px)',
                animation: 'clapperSnap 0.9s ease-out forwards',
              }}
            />
            {/* Red clapperboard slate */}
            <div className="rounded-b-xl border-2 border-t-0 border-red-500 bg-gradient-to-b from-red-950 via-red-900/95 to-neutral-950 p-5 shadow-[0_20px_60px_rgba(220,38,38,0.45)]">
              <div className="flex items-center justify-between border-b border-red-500/40 pb-2.5">
                <div className="flex items-center gap-2">
                  <Clapperboard className="h-5 w-5 text-red-300" />
                  <span className="font-mono text-lg font-black uppercase tracking-wider text-white">
                    Strike {strikeClapper.strikeNum} / {MAX_STRIKES}
                  </span>
                </div>
                <span className="rounded-md bg-red-500/30 px-2 py-0.5 font-mono text-[11px] font-bold uppercase text-red-200">
                  {strikeClapper.isGameOver ? 'Game Over' : 'Cut!'}
                </span>
              </div>

              <div className="mt-3 grid grid-cols-2 gap-2.5 font-mono">
                <div className="rounded-lg border border-red-500/30 bg-black/45 p-2.5">
                  <div className="text-[10px] uppercase tracking-wider text-red-300/80">Current Score</div>
                  <div className="mt-0.5 text-2xl font-bold text-white">{strikeClapper.score}</div>
                </div>
                <div className="rounded-lg border border-amber-400/30 bg-black/45 p-2.5">
                  <div className="flex items-center justify-between text-[10px] uppercase tracking-wider text-amber-300/90">
                    <span>High Score</span>
                    {strikeClapper.score > highScore && strikeClapper.score > 0 && (
                      <span className="rounded bg-amber-400/20 px-1 text-[9px] font-bold text-amber-200">NEW!</span>
                    )}
                  </div>
                  <div className="mt-0.5 text-2xl font-bold text-amber-300">{strikeClapper.highScore}</div>
                </div>
              </div>

              <div className="mt-3 flex items-center justify-between rounded-lg border border-red-500/25 bg-black/35 px-3 py-2 text-xs">
                <span className="truncate text-red-100">
                  Answer: <span className="font-semibold text-white">{strikeClapper.missedTitle}</span>
                </span>
                <span className="ml-2 shrink-0 font-mono text-red-200">
                  {strikeClapper.correctCount} correct
                </span>
              </div>
            </div>
          </div>
        </div>
      )}
    </div>
  );
}
