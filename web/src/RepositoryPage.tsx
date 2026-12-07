import { useEffect, useMemo, useState } from "react";
import type { FormEvent, ReactNode } from "react";
import {
  ArrowLeft,
  ArrowRight,
  Check,
  ChevronRight,
  CircleHelp,
  ExternalLink,
  FileCode2,
  GitPullRequest,
  LoaderCircle,
  Plus,
  Save,
  Settings2,
  ShieldCheck,
} from "lucide-react";
import { api } from "./api";
import { EmptyState, formatDate, PageHeading, StatusPill } from "./components";
import type { RepositoryDetail, RunSummary, Settings } from "./types";

const defaultSettings: Settings = {
  ignore_paths: [],
  min_severity: "low",
  min_confidence: 0.7,
  max_comments: 10,
  instructions: "",
  fail_check_on: "none",
  post_summary_when_clean: true,
};

function settingsDraft(detail: RepositoryDetail): Settings {
  return {
    ...defaultSettings,
    ...detail.settings.dashboard,
    ignore_paths: detail.settings.dashboard.ignore_paths ?? [],
    min_severity: detail.settings.dashboard.min_severity ?? "low",
    min_confidence: detail.settings.dashboard.min_confidence ?? 0.7,
    max_comments: detail.settings.dashboard.max_comments ?? 10,
    instructions: detail.settings.dashboard.instructions ?? "",
    fail_check_on: detail.settings.dashboard.fail_check_on ?? "none",
    post_summary_when_clean:
      detail.settings.dashboard.post_summary_when_clean ?? true,
  };
}

export default function RepositoryPage({
  id,
  onNavigate,
  onUpdated,
}: {
  id: number;
  onNavigate: (path: string) => void;
  onUpdated: (repository: RepositoryDetail) => void;
}) {
  const [detail, setDetail] = useState<RepositoryDetail | null>(null);
  const [runs, setRuns] = useState<RunSummary[]>([]);
  const [draft, setDraft] = useState<Settings>(defaultSettings);
  const [enabled, setEnabled] = useState(false);
  const [pullNumber, setPullNumber] = useState("");
  const [loading, setLoading] = useState(true);
  const [saving, setSaving] = useState(false);
  const [requesting, setRequesting] = useState(false);
  const [error, setError] = useState("");
  const [notice, setNotice] = useState("");

  useEffect(() => {
    let active = true;
    setLoading(true);
    setError("");
    Promise.all([api.repository(id), api.runs(id)])
      .then(([repository, runPage]) => {
        if (!active) return;
        setDetail(repository);
        setDraft(settingsDraft(repository));
        setEnabled(repository.enabled);
        setRuns(runPage.items);
      })
      .catch((cause: unknown) => {
        if (active) setError(cause instanceof Error ? cause.message : "Could not load this repository.");
      })
      .finally(() => {
        if (active) setLoading(false);
      });
    return () => { active = false; };
  }, [id]);

  const canManage = detail?.permission === "admin";
  const canRequest = detail?.permission === "admin" || detail?.permission === "write";
  const changed = useMemo(
    () => !!detail && (enabled !== detail.enabled || JSON.stringify(draft) !== JSON.stringify(settingsDraft(detail))),
    [detail, draft, enabled],
  );

  async function saveSettings(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (!detail) return;
    setSaving(true);
    setError("");
    setNotice("");
    try {
      const updated = await api.updateRepository(id, {
        enabled,
        settings: {
          ...draft,
          ignore_paths: draft.ignore_paths.map((path) => path.trim()).filter(Boolean),
        },
      });
      setDetail(updated);
      setDraft(settingsDraft(updated));
      setEnabled(updated.enabled);
      onUpdated(updated);
      setNotice("Repository settings saved.");
    } catch (cause) {
      setError(cause instanceof Error ? cause.message : "Could not save settings.");
    } finally {
      setSaving(false);
    }
  }

  async function requestReview(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const number = Number(pullNumber);
    if (!Number.isInteger(number) || number < 1) {
      setError("Enter a valid pull request number.");
      return;
    }
    setRequesting(true);
    setError("");
    setNotice("");
    try {
      const result = await api.requestReview(id, number);
      setNotice(`Review queued for pull request #${number}.`);
      setPullNumber("");
      onNavigate(`#run/${result.run_id}`);
    } catch (cause) {
      setError(cause instanceof Error ? cause.message : "Could not queue the review.");
    } finally {
      setRequesting(false);
    }
  }

  if (loading) {
    return <div className="page-loading"><div className="spinner" /><span>Loading repository…</span></div>;
  }
  if (!detail) {
    return (
      <>
        <button className="back-link" onClick={() => onNavigate("#repositories")}><ArrowLeft size={15} /> Repositories</button>
        <EmptyState icon={<CircleHelp size={20} />} title="Repository not available" description={error || "You may no longer have access to this repository."} />
      </>
    );
  }

  const configStatus = detail.settings.file.status;

  return (
    <>
      <button className="back-link" onClick={() => onNavigate("#repositories")}><ArrowLeft size={15} /> All repositories</button>
      <PageHeading
        eyebrow="REPOSITORY SETTINGS"
        title={detail.full_name}
        description={`Review rules and activity for ${detail.default_branch || "the default branch"}.`}
        action={
          detail.enabled ? (
            <span className="repository-active"><span /> Reviews enabled</span>
          ) : (
            <span className="repository-inactive">Reviews paused</span>
          )
        }
      />

      {error && <div className="error-banner">{error}</div>}
      {notice && <div className="success-banner"><Check size={15} /> {notice}</div>}

      <div className="repo-detail-layout">
        <div className="repo-detail-main">
          <section className="panel settings-panel">
            <div className="section-heading settings-heading">
              <div>
                <span className="panel-icon panel-icon-violet"><Settings2 size={17} /></span>
                <div><h2>Review configuration</h2><p>Set the review behavior for this repository.</p></div>
              </div>
              {!canManage && <span className="read-only-label">Read only</span>}
            </div>

            <form onSubmit={(event) => void saveSettings(event)}>
              <div className="enable-setting">
                <span className={`setting-toggle-icon ${enabled ? "toggle-enabled" : ""}`}><ShieldCheck size={18} /></span>
                <div className="enable-setting-copy"><strong>Automatic reviews</strong><span>Review pull requests when they’re opened, updated, or marked ready.</span></div>
                <button
                  type="button"
                  className={`switch ${enabled ? "switch-on" : ""}`}
                  disabled={!canManage}
                  onClick={() => setEnabled((value) => !value)}
                  aria-label={enabled ? "Pause automatic reviews" : "Enable automatic reviews"}
                ><i /></button>
              </div>

              <div className="settings-divider" />
              <div className="settings-section-title">
                <div><strong>Finding thresholds</strong><span>Choose which findings are surfaced to your team.</span></div>
              </div>

              <div className="settings-fields">
                <Field label="Minimum severity" source={detail.settings.sources.min_severity}>
                  <select
                    value={draft.min_severity}
                    disabled={!canManage}
                    onChange={(event) => setDraft({ ...draft, min_severity: event.target.value as Settings["min_severity"] })}
                  >
                    {["low", "medium", "high", "critical"].map((item) => <option key={item} value={item}>{capitalize(item)}</option>)}
                  </select>
                </Field>
                <Field label="Minimum confidence" source={detail.settings.sources.min_confidence} hint="Findings below this confidence are filtered out.">
                  <div className="number-suffix">
                    <input
                      type="number"
                      min="0.1"
                      max="1"
                      step="0.05"
                      value={draft.min_confidence}
                      disabled={!canManage}
                      onChange={(event) => setDraft({ ...draft, min_confidence: Number(event.target.value) })}
                    />
                    <span>{Math.round(draft.min_confidence * 100)}%</span>
                  </div>
                </Field>
                <Field label="Maximum inline comments" source={detail.settings.sources.max_comments} hint="Additional findings are included in the review summary.">
                  <input
                    type="number"
                    min="1"
                    max="50"
                    value={draft.max_comments}
                    disabled={!canManage}
                    onChange={(event) => setDraft({ ...draft, max_comments: Number(event.target.value) })}
                  />
                </Field>
                <Field label="Fail check on" source={detail.settings.sources.fail_check_on} hint="The check stays neutral unless a finding reaches this severity.">
                  <select
                    value={draft.fail_check_on}
                    disabled={!canManage}
                    onChange={(event) => setDraft({ ...draft, fail_check_on: event.target.value as Settings["fail_check_on"] })}
                  >
                    {["none", "critical", "high", "medium", "low"].map((item) => <option key={item} value={item}>{capitalize(item)}</option>)}
                  </select>
                </Field>
              </div>

              <div className="settings-divider" />
              <Field label="Ignored paths" source={detail.settings.sources.ignore_paths} hint="One glob pattern per line. These paths will not be sent for review.">
                <textarea
                  rows={3}
                  value={draft.ignore_paths.join("\n")}
                  disabled={!canManage}
                  onChange={(event) => setDraft({ ...draft, ignore_paths: event.target.value.split("\n") })}
                  placeholder={"docs/generated/**\n*.snap"}
                />
              </Field>
              <Field label="Custom review instructions" source={detail.settings.sources.instructions} hint="Repository-specific context for MergeMind. Keep it under 2,000 characters.">
                <textarea
                  rows={4}
                  maxLength={2000}
                  value={draft.instructions}
                  disabled={!canManage}
                  onChange={(event) => setDraft({ ...draft, instructions: event.target.value })}
                  placeholder="What should MergeMind know about this codebase?"
                />
                <span className="character-count">{draft.instructions.length} / 2,000</span>
              </Field>

              <div className="setting-checkbox-row">
                <label className="checkbox-control">
                  <input
                    type="checkbox"
                    checked={draft.post_summary_when_clean}
                    disabled={!canManage}
                    onChange={(event) => setDraft({ ...draft, post_summary_when_clean: event.target.checked })}
                  />
                  <span className="checkbox-ui"><Check size={12} /></span>
                  <span><strong>Post a summary when no findings are reported</strong><small>Full reviews will still leave a clear result on the pull request.</small></span>
                </label>
                <span className="source-label">From {sourceName(detail.settings.sources.post_summary_when_clean)}</span>
              </div>

              {canManage && (
                <div className="settings-form-footer">
                  <span>{changed ? "You have unsaved changes" : "Save to apply your dashboard overrides."}</span>
                  <button className="button button-primary" type="submit" disabled={!changed || saving}>
                    {saving ? <LoaderCircle size={15} className="spin" /> : <Save size={15} />}
                    {saving ? "Saving…" : "Save changes"}
                  </button>
                </div>
              )}
            </form>
          </section>

          <section className="panel run-history-panel">
            <div className="section-heading">
              <div><h2>Review history</h2><p>Recent reviews for this repository.</p></div>
              <span className="history-count">{runs.length} {runs.length === 1 ? "run" : "runs"}</span>
            </div>
            {runs.length === 0 ? (
              <EmptyState
                icon={<GitPullRequest size={19} />}
                title="No reviews yet"
                description="Once MergeMind reviews a pull request, the run and its findings will appear here."
              />
            ) : (
              <div className="run-history-list">
                {runs.map((run) => (
                  <button className="run-history-row" key={run.id} onClick={() => onNavigate(`#run/${run.id}`)}>
                    <span className="run-history-icon"><GitPullRequest size={16} /></span>
                    <span className="run-history-main">
                      <strong>{run.pull_request ? `#${run.pull_request.number} ${run.pull_request.title}` : `Review run ${run.id}`}</strong>
                      <small>{run.pull_request?.author ? `by ${run.pull_request.author} · ` : ""}{formatDate(run.created_at)} <span className="cell-dot">·</span> {run.mode} review</small>
                    </span>
                    <StatusPill status={run.status} />
                    <span className="run-cost">${run.cost.usd}</span>
                    <ChevronRight size={16} className="muted-icon" />
                  </button>
                ))}
              </div>
            )}
          </section>
        </div>

        <aside className="repo-detail-side">
          <section className="panel quick-review-panel">
            <div className="quick-review-icon"><GitPullRequest size={18} /></div>
            <h2>Run a review</h2>
            <p>Request a fresh, full review of an open pull request.</p>
            {canRequest ? (
              <form onSubmit={(event) => void requestReview(event)}>
                <label className="input-label" htmlFor="pull-number">Pull request number</label>
                <div className="review-request-input">
                  <span>#</span>
                  <input
                    id="pull-number"
                    type="number"
                    min="1"
                    value={pullNumber}
                    onChange={(event) => setPullNumber(event.target.value)}
                    placeholder="e.g. 42"
                    required
                  />
                  <button className="button button-primary" disabled={requesting}>
                    {requesting ? <LoaderCircle size={15} className="spin" /> : <Plus size={15} />}
                    Review
                  </button>
                </div>
                <span className="field-hint">You need push access to request a review.</span>
              </form>
            ) : (
              <div className="permission-note"><ShieldCheck size={15} /> Push access is required to request reviews.</div>
            )}
          </section>

          <section className="panel config-file-panel">
            <div className="config-file-heading">
              <span className="config-file-icon"><FileCode2 size={17} /></span>
              <div><h3>Repository config</h3><span>.mergemind.yml</span></div>
              <ExternalLink size={14} className="muted-icon" />
            </div>
            <div className={`config-file-status config-${configStatus}`}>
              <span />
              {configStatus === "found" ? "Config file found" : configStatus === "absent" ? "No config file" : configStatus === "invalid" ? "Config file has errors" : "Config unavailable"}
            </div>
            {detail.settings.file.error && <p className="config-file-error">{detail.settings.file.error}</p>}
            <p className="config-file-note">
              {configStatus === "found"
                ? "File settings override dashboard values where both are set."
                : "Add a .mergemind.yml on the default branch to define repository-specific review rules."}
            </p>
            <div className="config-file-help"><CircleHelp size={14} /> Settings are read from the base branch.</div>
          </section>

          <section className="review-behavior-card">
            <div className="review-behavior-icon"><ShieldCheck size={17} /></div>
            <strong>Human-first reviews</strong>
            <span>MergeMind posts comments, never approves or blocks a pull request unless you choose a check threshold.</span>
            <button onClick={() => onNavigate("#usage")}>View AI usage <ArrowRight size={13} /></button>
          </section>
        </aside>
      </div>
    </>
  );
}

function Field({
  label,
  source,
  hint,
  children,
}: {
  label: string;
  source?: string;
  hint?: string;
  children: ReactNode;
}) {
  return (
    <label className="settings-field">
      <span className="field-heading">
        <strong>{label}</strong>
        {source && <span className={`source-label source-${source}`}>{sourceName(source)}</span>}
      </span>
      {hint && <span className="field-hint">{hint}</span>}
      {children}
    </label>
  );
}

function capitalize(value: string) {
  return value === "none" ? "Never" : value.charAt(0).toUpperCase() + value.slice(1);
}

function sourceName(value?: string) {
  switch (value) {
    case "file": return ".mergemind.yml";
    case "dashboard": return "Dashboard";
    default: return "Default";
  }
}
