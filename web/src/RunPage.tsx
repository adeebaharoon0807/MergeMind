import { useEffect, useState } from "react";
import type { ReactNode } from "react";
import ReactMarkdown from "react-markdown";
import {
  ArrowLeft,
  CheckCircle2,
  ChevronRight,
  CircleDollarSign,
  Clock3,
  Code2,
  FileCode2,
  GitPullRequest,
  LoaderCircle,
  ShieldAlert,
  Sparkles,
} from "lucide-react";
import { api } from "./api";
import {
  EmptyState,
  formatDate,
  PageHeading,
  SeverityPill,
  StatusPill,
} from "./components";
import type { RunDetail } from "./types";

const activeStatuses = new Set(["queued", "running", "publishing"]);

export default function RunPage({
  id,
  onNavigate,
}: {
  id: number;
  onNavigate: (path: string) => void;
}) {
  const [run, setRun] = useState<RunDetail | null>(null);
  const [includeRejected, setIncludeRejected] = useState(false);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");

  useEffect(() => {
    let active = true;
    let timer: ReturnType<typeof setTimeout> | undefined;
    const load = async (initial: boolean) => {
      if (initial) setLoading(true);
      try {
        const detail = await api.run(id, includeRejected);
        if (!active) return;
        setRun(detail);
        setError("");
        if (activeStatuses.has(detail.status)) {
          timer = setTimeout(() => void load(false), 5000);
        }
      } catch (cause) {
        if (active) setError(cause instanceof Error ? cause.message : "Could not load review details.");
      } finally {
        if (initial && active) setLoading(false);
      }
    };
    void load(true);
    return () => {
      active = false;
      if (timer) clearTimeout(timer);
    };
  }, [id, includeRejected]);

  if (loading) {
    return <div className="page-loading"><div className="spinner" /><span>Loading review…</span></div>;
  }
  if (!run) {
    return (
      <>
        <button className="back-link" onClick={() => onNavigate("#repositories")}><ArrowLeft size={15} /> Repositories</button>
        <EmptyState icon={<GitPullRequest size={19} />} title="Review not found" description={error || "This review may no longer be available to your account."} />
      </>
    );
  }

  const findings = run.findings.filter(
    (finding) => includeRejected || finding.status !== "rejected",
  );
  const visibleCount = run.findings.filter((finding) => finding.status !== "rejected").length;
  const isActive = activeStatuses.has(run.status);

  return (
    <>
      <button className="back-link" onClick={() => onNavigate(`#repo/${run.repository_id}`)}><ArrowLeft size={15} /> Repository</button>
      <PageHeading
        eyebrow="REVIEW RUN"
        title={run.pull_request ? `Pull request #${run.pull_request.number}` : `Review run ${run.id}`}
        description={run.pull_request?.title ?? "Detailed report of the MergeMind review."}
        action={<StatusPill status={run.status} />}
      />

      {error && <div className="error-banner">{error}</div>}

      {isActive && (
        <div className="run-progress-banner">
          <span className="run-progress-icon"><LoaderCircle size={17} className="spin" /></span>
          <div><strong>Review in progress</strong><span>This page refreshes automatically while the run is active.</span></div>
          <span className="run-progress-step">{run.status.replaceAll("_", " ")}</span>
        </div>
      )}
      {run.status_reason && !isActive && (
        <div className={`run-reason-banner ${run.status === "failed" ? "reason-danger" : ""}`}>
          <ShieldAlert size={16} /><span>{run.status_reason}</span>
        </div>
      )}

      <section className="run-metrics-grid">
        <RunMetric icon={<Sparkles size={17} />} label="Findings" value={visibleCount} detail={`${run.findings.filter((finding) => finding.status === "published").length} posted inline`} tone="violet" />
        <RunMetric icon={<CircleDollarSign size={17} />} label="AI cost" value={`$${run.cost.usd}`} detail={`${run.tokens.input.toLocaleString()} input · ${run.tokens.output.toLocaleString()} output tokens`} tone="green" />
        <RunMetric icon={<Clock3 size={17} />} label="Started" value={formatDate(run.started_at ?? run.created_at)} detail={run.finished_at ? `Finished ${formatDate(run.finished_at)}` : "Run duration in progress"} tone="blue" />
        <RunMetric icon={<Code2 size={17} />} label="Review mode" value={capitalize(run.mode || "full")} detail={`${run.trigger.replaceAll("_", " ")} trigger`} tone="amber" />
      </section>

      <div className="run-detail-layout">
        <div className="run-findings-column">
          <section className="panel findings-panel">
            <div className="section-heading findings-heading">
              <div><h2>Findings</h2><p>Verified issues identified in this review.</p></div>
              <button
                className={`toggle-rejected ${includeRejected ? "toggle-rejected-active" : ""}`}
                onClick={() => setIncludeRejected((value) => !value)}
              >
                {includeRejected ? "Hide rejected" : "Show rejected"}
                <span className={`switch switch-tiny ${includeRejected ? "switch-on" : ""}`}><i /></span>
              </button>
            </div>
            {findings.length === 0 ? (
              <EmptyState
                icon={<CheckCircle2 size={20} />}
                title={run.findings.length === 0 ? "No actionable findings" : "No findings to show"}
                description={run.findings.length === 0 ? "MergeMind did not find any issues that passed the configured review thresholds." : "Try showing rejected findings to see what the verifier filtered out."}
              />
            ) : (
              <div className="finding-list">
                {findings.map((finding) => (
                  <article className={`finding-card ${finding.status === "rejected" ? "finding-rejected" : ""}`} key={finding.id}>
                    <div className="finding-card-top">
                      <div className="finding-tags">
                        <SeverityPill severity={finding.severity} />
                        <span className="finding-category">{finding.category}</span>
                        {finding.status !== "candidate" && <span className={`finding-status finding-status-${finding.status}`}>{finding.status.replaceAll("_", " ")}</span>}
                      </div>
                      <span className="finding-confidence">{Math.round(finding.confidence * 100)}% confidence</span>
                    </div>
                    <h3>{finding.title}</h3>
                    <div className="finding-location">
                      <FileCode2 size={14} />
                      <code>{finding.path}</code>
                      <span>:{finding.start_line}{finding.end_line !== finding.start_line ? `–${finding.end_line}` : ""}</span>
                      <span className="finding-side">{finding.side === "RIGHT" ? "new code" : "base code"}</span>
                    </div>
                    <p className="finding-body">{finding.body}</p>
                    {finding.suggestion && (
                      <details className="finding-suggestion">
                        <summary><Sparkles size={14} /> Suggested fix <ChevronRight size={14} /></summary>
                        <pre><code>{finding.suggestion}</code></pre>
                      </details>
                    )}
                  </article>
                ))}
              </div>
            )}
          </section>
        </div>

        <aside className="run-summary-column">
          <section className="panel run-summary-panel">
            <div className="section-heading"><div><h2>Review summary</h2><p>What MergeMind reported on GitHub.</p></div></div>
            {run.summary ? (
              <div className="markdown-summary"><ReactMarkdown>{run.summary}</ReactMarkdown></div>
            ) : (
              <div className="summary-clean"><CheckCircle2 size={18} /><span>No summary was recorded for this run.</span></div>
            )}
            {run.github_review_id && (
              <div className="github-review-link"><CheckCircle2 size={15} /><span>Published as GitHub review #{run.github_review_id}</span></div>
            )}
          </section>
          <section className="panel run-info-panel">
            <div className="section-heading"><div><h2>Run details</h2></div></div>
            <InfoRow label="Run ID" value={`#${run.id}`} />
            <InfoRow label="Commit" value={run.head_sha.slice(0, 8)} mono />
            <InfoRow label="Model" value={run.model || "—"} />
            <InfoRow label="Prompt version" value={run.prompt_version || "—"} />
            <InfoRow label="Started" value={formatDate(run.started_at ?? run.created_at)} />
            {run.pull_request && (
              <button className="run-info-link" onClick={() => onNavigate(`#repo/${run.repository_id}`)}>
                <GitPullRequest size={14} /> PR #{run.pull_request.number} <ChevronRight size={14} />
              </button>
            )}
          </section>
          {run.status === "completed" && visibleCount === 0 && (
            <div className="run-clean-card"><CheckCircle2 size={17} /><div><strong>All clear</strong><span>No actionable issues found in this run.</span></div></div>
          )}
        </aside>
      </div>
    </>
  );
}

function RunMetric({
  icon,
  label,
  value,
  detail,
  tone,
}: {
  icon: ReactNode;
  label: string;
  value: string | number;
  detail: string;
  tone: string;
}) {
  return (
    <div className="panel run-metric">
      <div className={`run-metric-icon metric-${tone}`}>{icon}</div>
      <div><span className="panel-label">{label}</span><strong>{value}</strong><small>{detail}</small></div>
    </div>
  );
}

function InfoRow({ label, value, mono }: { label: string; value: string; mono?: boolean }) {
  return <div className="run-info-row"><span>{label}</span><strong className={mono ? "mono" : ""}>{value}</strong></div>;
}

function capitalize(value: string) {
  return value.charAt(0).toUpperCase() + value.slice(1);
}
