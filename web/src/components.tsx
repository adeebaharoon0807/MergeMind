import type { ReactNode } from "react";
import {
  ArrowDownRight,
  ArrowUpRight,
  Check,
  CircleHelp,
  Clock3,
  LoaderCircle,
  Minus,
  X,
} from "lucide-react";

export function PageHeading({
  eyebrow,
  title,
  description,
  action,
}: {
  eyebrow?: string;
  title: string;
  description?: string;
  action?: ReactNode;
}) {
  return (
    <div className="page-heading">
      <div>
        {eyebrow && <div className="eyebrow">{eyebrow}</div>}
        <h1>{title}</h1>
        {description && <p>{description}</p>}
      </div>
      {action && <div className="heading-action">{action}</div>}
    </div>
  );
}

export function StatusPill({ status }: { status: string }) {
  const normalized = status.toLowerCase();
  const variant = ["completed", "success", "active", "published"].includes(
    normalized,
  )
    ? "success"
    : ["running", "publishing", "queued", "pending"].includes(normalized)
      ? "progress"
      : ["failed", "error", "suspended"].includes(normalized)
        ? "danger"
        : ["skipped", "superseded", "neutral", "ignored"].includes(normalized)
          ? "muted"
          : "muted";
  const Icon =
    variant === "success"
      ? Check
      : variant === "progress"
        ? Clock3
        : variant === "danger"
          ? X
          : Minus;

  return (
    <span className={`status-pill status-${variant}`}>
      {variant === "progress" ? (
        <LoaderCircle size={13} className="spin" />
      ) : (
        <Icon size={13} />
      )}
      {status.replaceAll("_", " ")}
    </span>
  );
}

export function SeverityPill({ severity }: { severity: string }) {
  return (
    <span className={`severity-pill severity-${severity.toLowerCase()}`}>
      <span className="severity-dot" />
      {severity}
    </span>
  );
}

export function EmptyState({
  icon,
  title,
  description,
  action,
}: {
  icon?: ReactNode;
  title: string;
  description: string;
  action?: ReactNode;
}) {
  return (
    <div className="empty-state">
      <div className="empty-icon">{icon ?? <CircleHelp size={20} />}</div>
      <h3>{title}</h3>
      <p>{description}</p>
      {action}
    </div>
  );
}

export function formatDate(value: string | null | undefined) {
  if (!value) return "—";
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return "—";
  return new Intl.DateTimeFormat(undefined, {
    month: "short",
    day: "numeric",
    year:
      date.getFullYear() === new Date().getFullYear() ? undefined : "numeric",
  }).format(date);
}

export function relativeDate(value: string | null | undefined) {
  if (!value) return "No recent activity";
  const time = new Date(value).getTime();
  if (Number.isNaN(time)) return "—";
  const hours = Math.max(0, Math.floor((Date.now() - time) / 3_600_000));
  if (hours < 1) return "Just now";
  if (hours < 24) return `${hours}h ago`;
  const days = Math.floor(hours / 24);
  return days === 1 ? "Yesterday" : `${days} days ago`;
}

export function shortMoney(value: string | number | undefined) {
  const amount = Number(value ?? "0");
  return new Intl.NumberFormat(undefined, {
    style: "currency",
    currency: "USD",
    maximumFractionDigits: amount < 1 ? 2 : 0,
  }).format(Number.isFinite(amount) ? amount : 0);
}

export function TrendMark({ value }: { value: number }) {
  if (value > 0) {
    return (
      <span className="trend trend-up">
        <ArrowUpRight size={14} /> {value}
      </span>
    );
  }
  if (value < 0) {
    return (
      <span className="trend trend-down">
        <ArrowDownRight size={14} /> {Math.abs(value)}
      </span>
    );
  }
  return <span className="trend trend-flat">—</span>;
}
