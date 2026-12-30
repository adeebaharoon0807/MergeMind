import {
  ArrowRight,
  ArrowUpRight,
  CircleDollarSign,
  Code2,
  GitPullRequest,
  Github,
  Layers3,
  ShieldCheck,
  Sparkles,
} from "lucide-react";
import type { ReactNode } from "react";
import { EmptyState, relativeDate, shortMoney, StatusPill } from "./components";
import type { Installation, Me, Repository, Usage } from "./types";

export default function OverviewPage({
  me,
  repositories,
  usages,
  installations,
  onNavigate,
}: {
  me: Me;
  repositories: Repository[];
  usages: Usage[];
  installations: Installation[];
  onNavigate: (path: string) => void;
}) {
  const enabledCount = repositories.filter((repo) => repo.enabled).length;
  const currentUsage = usages.reduce(
    (total, usage) => ({
      spent: total.spent + usage.current.spent.micro_usd,
      limit: total.limit + usage.current.limit.micro_usd,
      reserved: total.reserved + usage.current.reserved.micro_usd,
      runs: total.runs + usage.current.run_count,
    }),
    { spent: 0, limit: 0, reserved: 0, runs: 0 },
  );
  const recentRuns = repositories
    .filter((repo) => repo.last_run)
    .sort(
      (a, b) =>
        new Date(b.last_run!.created_at).getTime() -
        new Date(a.last_run!.created_at).getTime(),
    )
    .slice(0, 5);
  const greeting =
    new Date().getHours() < 12
      ? "Good morning"
      : new Date().getHours() < 18
        ? "Good afternoon"
        : "Good evening";
  const budgetPercent = currentUsage.limit
    ? Math.min(
        100,
        ((currentUsage.spent + currentUsage.reserved) / currentUsage.limit) * 100,
      )
    : 0;

  return (
    <>
      <section className="welcome-banner">
        <div className="welcome-copy">
          <div className="eyebrow welcome-eyebrow"><Sparkles size={13} /> YOUR REVIEW WORKSPACE</div>
          <h1>{greeting}, {me.user.login} <span className="wave">✦</span></h1>
          <p>Here’s what’s happening across your repositories today.</p>
          <button className="button button-light" onClick={() => onNavigate("#repositories")}>
            View repositories <ArrowRight size={15} />
          </button>
        </div>
        <div className="welcome-illustration" aria-hidden="true">
          <div className="welcome-orbit orbit-a" />
          <div className="welcome-orbit orbit-b" />
          <div className="welcome-code-card">
            <div className="code-card-head"><span /><span /><span /><i>pull_request.go</i></div>
            <div className="code-lines">
              <span><b>01</b><i className="code-purple">func</i> reviewPullRequest(</span>
              <span><b>02</b>  ctx <i className="code-blue">context.Context</i>,</span>
              <span><b>03</b>  diff <i className="code-blue">[]byte</i>,</span>
              <span><b>04</b>) <i className="code-purple">error</i> {'{'}</span>
              <span><b>05</b>  <i className="code-green">return</i> engine.Review(ctx, diff)</span>
              <span><b>06</b>{'}'}</span>
            </div>
            <div className="code-card-check"><ShieldCheck size={14} /> Review complete</div>
          </div>
          <div className="welcome-spark welcome-spark-one">✦</div>
          <div className="welcome-spark welcome-spark-two">✳</div>
        </div>
        <div className="welcome-grid" />
      </section>

      <section className="stat-grid" aria-label="Workspace summary">
        <StatCard
          label="Repositories"
          value={repositories.length}
          detail={`${enabledCount} enabled for review`}
          icon={<Github size={18} />}
          color="blue"
          onClick={() => onNavigate("#repositories")}
        />
        <StatCard
          label="Review runs"
          value={currentUsage.runs}
          detail="this month"
          icon={<GitPullRequest size={18} />}
          color="violet"
        />
        <StatCard
          label="AI spend"
          value={shortMoney(currentUsage.spent / 1_000_000)}
          detail={`of ${shortMoney(currentUsage.limit / 1_000_000)} monthly budget`}
          icon={<CircleDollarSign size={18} />}
          color="green"
          progress={budgetPercent}
        />
        <StatCard
          label="Workspaces"
          value={installations.length}
          detail={`${installations.reduce((sum, item) => sum + item.repository_count, 0)} connected repositories`}
          icon={<Layers3 size={18} />}
          color="amber"
        />
      </section>

      <section className="overview-grid">
        <div className="panel activity-panel">
          <div className="section-heading">
            <div>
              <h2>Recent review activity</h2>
              <p>Your latest runs across connected repositories.</p>
            </div>
            <button className="text-button" onClick={() => onNavigate("#repositories")}>
              All repositories <ArrowRight size={14} />
            </button>
          </div>
          {recentRuns.length === 0 ? (
            <EmptyState
              icon={<GitPullRequest size={19} />}
              title="Your review activity will show up here"
              description="Open or update a pull request in an enabled repository to start a review."
              action={
                <button className="button button-secondary" onClick={() => onNavigate("#repositories")}>
                  Browse repositories
                </button>
              }
            />
          ) : (
            <div className="activity-list">
              {recentRuns.map((repo) => (
                <button
                  className="activity-row"
                  key={repo.id}
                  onClick={() => onNavigate(`#repo/${repo.id}`)}
                >
                  <span className="activity-repo-icon"><Code2 size={16} /></span>
                  <span className="activity-main">
                    <strong>{repo.full_name}</strong>
                    <span>
                      {repo.last_run?.trigger.replaceAll("_", " ")} review
                      <span className="activity-separator">·</span>
                      {relativeDate(repo.last_run?.created_at)}
                    </span>
                  </span>
                  <StatusPill status={repo.last_run?.status ?? "unknown"} />
                  <ArrowRight className="activity-arrow" size={15} />
                </button>
              ))}
            </div>
          )}
        </div>

        <div className="panel budget-panel">
          <div className="section-heading">
            <div>
              <h2>Monthly budget</h2>
              <p>AI spend across your workspace.</p>
            </div>
            <span className="panel-icon panel-icon-green"><CircleDollarSign size={17} /></span>
          </div>
          <div className="budget-number">
            {shortMoney(currentUsage.spent / 1_000_000)}
            <span> / {shortMoney(currentUsage.limit / 1_000_000)}</span>
          </div>
          <div className="budget-caption">
            <span>Spent this month</span>
            <span>{budgetPercent.toFixed(0)}% used</span>
          </div>
          <div className="budget-track budget-track-large">
            <span style={{ width: `${budgetPercent}%` }} />
          </div>
          <div className="budget-foot">
            <span><i className="legend-dot legend-spent" /> Spent</span>
            <span><i className="legend-dot legend-reserved" /> {shortMoney(currentUsage.reserved / 1_000_000)} reserved</span>
          </div>
          <div className="budget-divider" />
          {installations.length ? (
            <div className="budget-installations">
              {installations.slice(0, 3).map((installation) => (
                <div className="budget-installation" key={installation.id}>
                  <span className="workspace-avatar">{installation.account_login.slice(0, 1).toUpperCase()}</span>
                  <span>{installation.account_login}</span>
                  <span className={`connection-mini ${installation.status === "active" ? "" : "connection-off"}`} />
                </div>
              ))}
            </div>
          ) : (
            <div className="budget-no-installation">No GitHub workspaces connected</div>
          )}
          <button className="text-button budget-link" onClick={() => onNavigate("#usage")}>
            View usage details <ArrowUpRight size={14} />
          </button>
        </div>
      </section>

      <section className="panel repo-preview-panel">
        <div className="section-heading">
          <div><h2>Repositories</h2><p>Review coverage at a glance.</p></div>
          <button className="text-button" onClick={() => onNavigate("#repositories")}>
            Manage repositories <ArrowRight size={14} />
          </button>
        </div>
        {repositories.length === 0 ? (
          <EmptyState
            icon={<Github size={19} />}
            title="No repositories found"
            description="Install the MergeMind GitHub App on a repository to get started."
          />
        ) : (
          <div className="repo-preview-list">
            {repositories.slice(0, 5).map((repo) => (
              <button
                className="repo-preview-row"
                key={repo.id}
                onClick={() => onNavigate(`#repo/${repo.id}`)}
              >
                <span className="repo-avatar"><Github size={16} /></span>
                <span className="repo-preview-name"><strong>{repo.full_name}</strong><span>{repo.default_branch || "default branch"}</span></span>
                <span className={`switch switch-small ${repo.enabled ? "switch-on" : ""}`} aria-label={repo.enabled ? "Enabled" : "Disabled"}>
                  <i />
                </span>
                <span className="repo-review-state">
                  {repo.last_run ? <StatusPill status={repo.last_run.status} /> : <span className="status-text">No reviews yet</span>}
                </span>
                <ArrowRight className="activity-arrow" size={15} />
              </button>
            ))}
          </div>
        )}
      </section>
    </>
  );
}

function StatCard({
  label,
  value,
  detail,
  icon,
  color,
  progress,
  onClick,
}: {
  label: string;
  value: string | number;
  detail: string;
  icon: ReactNode;
  color: string;
  progress?: number;
  onClick?: () => void;
}) {
  const content = (
    <>
      <div className="stat-card-top">
        <span>{label}</span>
        <span className={`stat-icon stat-icon-${color}`}>{icon}</span>
      </div>
      <strong className="stat-value">{value}</strong>
      <span className="stat-detail">{detail}</span>
      {progress !== undefined && (
        <span className="stat-progress"><i style={{ width: `${progress}%` }} /></span>
      )}
    </>
  );
  return onClick ? (
    <button className="panel stat-card stat-card-button" onClick={onClick}>{content}</button>
  ) : (
    <div className="panel stat-card">{content}</div>
  );
}
