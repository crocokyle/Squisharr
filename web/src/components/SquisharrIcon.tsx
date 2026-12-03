export function SquisharrIcon({ className = 'h-5 w-5' }: { className?: string }) {
  return (
    <svg
      xmlns="http://www.w3.org/2000/svg"
      viewBox="0 0 24 24"
      fill="currentColor"
      aria-hidden="true"
      className={className}
    >
      <rect x="10.5" y="4" width="3" height="16" rx="1.2" />
      <path d="M2 10.5h4.2V8.2c0-.5.6-.8 1-.4l3.1 3.5c.3.4.3 1 0 1.4l-3.1 3.5c-.4.4-1 .1-1-.4v-2.3H2c-.6 0-1-.4-1-1v-1c0-.6.4-1 1-1z" />
      <path d="M22 10.5h-4.2V8.2c0-.5-.6-.8-1-.4l-3.1 3.5c-.3.4-.3 1 0 1.4l3.1 3.5c.4.4 1 .1 1-.4v-2.3H22c.6 0 1-.4 1-1v-1c0-.6-.4-1-1-1z" />
    </svg>
  );
}
