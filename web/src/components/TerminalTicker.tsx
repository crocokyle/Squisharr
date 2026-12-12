import { useEffect, useRef, useState } from 'react';

interface TerminalTickerProps {
  text: string;
  prefix?: string;
  className?: string;
  testId?: string;
}

function messageTemplateKey(s: string): string {
  return s.replace(/\d+(\.\d+)?/g, '#');
}

/**
 * Skinny terminal-style status line that streams/types out updates character-by-character
 * when the underlying message template changes, while updating numeric values in-place.
 */
export function TerminalTicker({ text, prefix = '>', className = '', testId }: TerminalTickerProps) {
  const [displayed, setDisplayed] = useState(text);
  const [typing, setTyping] = useState(false);
  const templateKey = messageTemplateKey(text);
  const prevTemplateRef = useRef(templateKey);
  const latestTextRef = useRef(text);
  latestTextRef.current = text;

  useEffect(() => {
    if (!typing) {
      setDisplayed(text);
    }
  }, [text, typing]);

  useEffect(() => {
    if (templateKey === prevTemplateRef.current) {
      return;
    }
    prevTemplateRef.current = templateKey;
    const curInitial = latestTextRef.current;
    if (!curInitial) {
      setDisplayed('');
      setTyping(false);
      return;
    }

    setDisplayed('');
    setTyping(true);
    let idx = 0;
    const stepMs = curInitial.length > 60 ? 12 : 18;
    const timer = window.setInterval(() => {
      idx += 1;
      const cur = latestTextRef.current;
      setDisplayed(cur.slice(0, idx));
      if (idx >= cur.length) {
        window.clearInterval(timer);
        setTyping(false);
      }
    }, stepMs);
    return () => window.clearInterval(timer);
  }, [templateKey]);

  return (
    <div
      data-testid={testId}
      title={text}
      className={`flex items-center gap-1.5 overflow-hidden rounded border border-neutral-800/80 bg-black/90 px-2.5 py-1 font-mono text-[11px] leading-tight text-neutral-300 ${className}`}
    >
      <span className="shrink-0 select-none text-emerald-400/90">{prefix}</span>
      <span className="truncate">
        {displayed}
        <span
          aria-hidden="true"
          className={`ml-0.5 inline-block w-1.5 align-middle ${
            typing ? 'animate-pulse text-emerald-400' : 'text-neutral-600'
          }`}
        >
          ▌
        </span>
      </span>
    </div>
  );
}
