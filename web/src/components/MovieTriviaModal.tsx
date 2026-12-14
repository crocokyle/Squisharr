import { useEffect, useRef, useState } from 'react';
import { Clock, Loader2, RotateCcw, Sparkles, Trophy, X } from 'lucide-react';
import { api, TriviaQuestion } from '../api';
import { TriviaIcon } from './TriviaIcon';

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

const QUESTION_SECONDS = 20;

export function MovieTriviaModal({ open, onClose }: MovieTriviaModalProps) {
  const [difficulty, setDifficulty] = useState<'easy' | 'medium' | 'hard'>('medium');
  const [loading, setLoading] = useState(false);
  const [errMsg, setErrMsg] = useState('');
  const [questions, setQuestions] = useState<TriviaQuestion[]>([]);
  const [totalPossible, setTotalPossible] = useState(0);
  const [currentIdx, setCurrentIdx] = useState(0);
  const [timeLeft, setTimeLeft] = useState(QUESTION_SECONDS);
  const [selectedIdx, setSelectedIdx] = useState<number | null>(null);
  const [revealed, setRevealed] = useState(false);
  const [answers, setAnswers] = useState<AnswerRecord[]>([]);
  const [finished, setFinished] = useState(false);
  const [animatedScore, setAnimatedScore] = useState(0);
  const advanceTimerRef = useRef<number | null>(null);

  const loadRound = async (diff: 'easy' | 'medium' | 'hard' = difficulty) => {
    if (advanceTimerRef.current !== null) {
      window.clearTimeout(advanceTimerRef.current);
      advanceTimerRef.current = null;
    }
    setLoading(true);
    setErrMsg('');
    setQuestions([]);
    setTotalPossible(0);
    setCurrentIdx(0);
    setTimeLeft(QUESTION_SECONDS);
    setSelectedIdx(null);
    setRevealed(false);
    setAnswers([]);
    setFinished(false);
    setAnimatedScore(0);
    try {
      const res = await api.getTriviaRound(diff);
      if (!res.questions || res.questions.length === 0) {
        setErrMsg('Not enough completed video jobs with preview screenshots yet (need at least 4 library titles and 1+ screenshot).');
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
    if (open) {
      loadRound();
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
        setFinished(true);
      } else {
        setCurrentIdx((idx) => idx + 1);
        setTimeLeft(QUESTION_SECONDS);
        setSelectedIdx(null);
        setRevealed(false);
      }
    }, 1350);
  };

  useEffect(() => {
    if (!open || loading || finished || revealed || !currentQ) return;
    const id = window.setInterval(() => {
      setTimeLeft((prev) => {
        if (prev <= 1) {
          window.clearInterval(id);
          handleReveal(null);
          return 0;
        }
        return prev - 1;
      });
    }, 1000);
    return () => window.clearInterval(id);
  }, [open, loading, finished, revealed, currentIdx, currentQ]);

  const finalScore = answers.reduce((sum, a) => sum + a.earnedPoints, 0);

  useEffect(() => {
    if (!finished) return;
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
  }, [finished, finalScore]);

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
      aria-label="Movie Trivia"
    >
      <div className="w-full max-w-4xl rounded-2xl border border-neutral-800 bg-neutral-950 p-6 shadow-2xl">
        <div className="mb-4 flex items-center justify-between gap-3">
          <div className="flex items-center gap-2.5">
            <div className="rounded-xl bg-purple-500/15 p-1.5">
              <TriviaIcon className="h-6 w-6" />
            </div>
            <div>
              <h2 className="text-base font-semibold text-white">Movie &amp; TV Trivia</h2>
              <p className="text-xs text-neutral-400">Guess the title from your transcoded frame screenshots</p>
            </div>
          </div>
          <div className="flex items-center gap-2">
            <div className="inline-flex rounded-lg border border-neutral-800 bg-black p-0.5 text-xs">
              {(['easy', 'medium', 'hard'] as const).map((d) => (
                <button
                  key={d}
                  type="button"
                  onClick={() => {
                    setDifficulty(d);
                    loadRound(d);
                  }}
                  className={`rounded-md px-2.5 py-1 capitalize transition-colors ${
                    difficulty === d
                      ? d === 'hard'
                        ? 'bg-rose-500/20 text-rose-300'
                        : d === 'easy'
                          ? 'bg-emerald-500/20 text-emerald-300'
                          : 'bg-amber-500/20 text-amber-300'
                      : 'text-neutral-400 hover:text-neutral-200'
                  }`}
                >
                  {d}
                </button>
              ))}
            </div>
            <button
              type="button"
              onClick={onClose}
              aria-label="Close Movie Trivia"
              className="rounded-lg p-1.5 text-neutral-400 hover:bg-neutral-900 hover:text-white"
            >
              <X className="h-4 w-4" />
            </button>
          </div>
        </div>

        {loading && (
          <div className="flex h-80 flex-col items-center justify-center gap-3 text-xs text-neutral-400">
            <Loader2 className="h-6 w-6 animate-spin text-purple-400" />
            <span>Picking 10 screenshots from your completed jobs...</span>
          </div>
        )}

        {!loading && errMsg && (
          <div className="rounded-xl border border-neutral-800 bg-black/60 p-6 text-center space-y-3">
            <p className="text-sm text-neutral-300">{errMsg}</p>
            <button
              type="button"
              onClick={onClose}
              className="rounded-lg border border-neutral-700 px-4 py-1.5 text-xs text-neutral-300 hover:bg-neutral-900"
            >
              Close
            </button>
          </div>
        )}

        {!loading && !errMsg && !finished && currentQ && (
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

        {!loading && !errMsg && finished && (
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
                onClick={onClose}
                className="rounded-lg border border-neutral-800 px-4 py-2 text-xs text-neutral-300 hover:bg-neutral-900"
              >
                Close
              </button>
              <button
                type="button"
                onClick={() => loadRound(difficulty)}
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
