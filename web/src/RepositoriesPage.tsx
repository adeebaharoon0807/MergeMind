import { useMemo, useState } from "react";
import {
  ArrowRight,
  Check,
  ChevronDown,
  Code2,
  ExternalLink,
  Github,
  LockKeyhole,
  Search,
  Settings2,
  SlidersHorizontal,
} from "lucide-react";
import { api } from "./api";
import { EmptyState, relativeDate, StatusPill } from "./components";
import type { Repository } from "./types";

export default function RepositoriesPage({
  repositories,
  onNavigate,
  onUpdate,
}: {
  repositories: Repository[];
  onNavigate: (path: string) => void;
  onUpdate: (repository: Repository) => void;
}) {
  const [query, setQuery] = useState("");
  const [filter, setFilter] = useState<"all" | "enabled" | "disabled">("all");
  const [busy, setBusy] = useState<number | null>(null);
  const [error, setError] = useState("");
  const canManage = (repo: Repository) => repo.permission === "admin";
  const visible = useMemo(
    () =>
      repositories.filter((repo) => {
        const matchesQuery = repo.full_name.toLowerCase().includes(query.toLowerCase());
        const matchesFilter =
          filter === "all" ||
          (filter === "enabled" && repo.enabled) ||
          (filter === "disabled" && !repo.enabled);
        return matchesQuery && matchesFilter;
      }),
    [filter, query, repositories],
  );

  async function toggleRepository(repo: Repository) {
    setBusy(repo.id);
    setError("");
    try {
      const updated = await api.updateRepository(repo.id, { enabled: !repo.enabled });
      onUpdate(updated);
    } catch (cause) {
      setError(cause instanceof Error ? cause.message : "Could not update repository.");
    } finally {
      setBusy(null);
    }
  }

  return (
    <>
      <div className="page-heading">
        <div>
          <div className="eyebrow">YOUR CODEBASE</div>
          <h1>Repositories</h1>
          <p>Choose which repositories MergeMind reviews and tune their review rules.</p>
        </div>
        <a
          className="button button-secondary"
          href="https://github.com/apps"
          target="_blank"
          rel="noreferrer"
        >
          <Github size={16} /> GitHub App <ExternalLink size={13} />
        </a>
      </div>

      <section className="repo-overview-strip">
        <div className="repo-overview-item"><span className="repo-overview-icon"><Github size={17} /></span><span><strong>{repositories.length}</strong><small>repositories connected</small></span></div>
        <span className="overview-divider" />
        <div className="repo-overview-item"><span className="repo-overview-icon icon-green"><Check size={17} /></span><span><strong>{repositories.filter((repo) => repo.enabled).length}</strong><small>enabled for reviews</small></span></div>
        <span className="overview-divider" />
        <div className="repo-overview-item"><span className="repo-overview-icon icon-violet"><Settings2 size={17} /></span><span><strong>{repositories.filter((repo) => repo.permission === "admin").length}</strong><small>you can configure</small></span></div>
      </section>

      {error && <div className="error-banner">{error}</div>}
      <section className="panel repositories-panel">
        <div className="repository-toolbar">
          <div className="search-field">
            <Search size={16} />
            <input
              value={query}
              onChange={(event) => setQuery(event.target.value)}
              placeholder="Search repositories…"
              aria-label="Search repositories"
            />
            {query && <button className="clear-search" onClick={() => setQuery("")} aria-label="Clear search">×</button>}
          </div>
          <label className="filter-select">
            <SlidersHorizontal size={15} />
            <select value={filter} onChange={(event) => setFilter(event.target.value as typeof filter)} aria-label="Filter repositories">
              <option value="all">All repositories</option>
              <option value="enabled">Enabled</option>
              <option value="disabled">Disabled</option>
            </select>
            <ChevronDown size={14} />
          </label>
        </div>
        <div className="repo-table-wrap">
          <table className="repo-table">
            <thead>
              <tr><th>REPOSITORY</th><th>LAST REVIEW</th><th>ACCESS</th><th>REVIEWS</th><th className="align-right">SETTINGS</th></tr>
            </thead>
            <tbody>
              {visible.map((repo) => (
                <tr key={repo.id} className="repo-table-row">
                  <td>
                    <button className="repo-table-name" onClick={() => onNavigate(`#repo/${repo.id}`)}>
                      <span className="repo-avatar"><Code2 size={16} /></span>
                      <span><strong>{repo.full_name}</strong><small>{repo.private ? <><LockKeyhole size={11} /> Private</> : "Public"}<span className="cell-dot">·</span>{repo.default_branch || "default branch"}</small></span>
                    </button>
                  </td>
                  <td>
                    {repo.last_run ? (
                      <span className="last-review-cell">
                        <StatusPill status={repo.last_run.status} />
                        <small>{relativeDate(repo.last_run.created_at)}</small>
                      </span>
                    ) : <span className="status-text">No reviews yet</span>}
                  </td>
                  <td><span className={`permission-pill permission-${repo.permission}`}>{repo.permission}</span></td>
                  <td>
                    <button
                      className={`switch ${repo.enabled ? "switch-on" : ""}`}
                      disabled={!canManage(repo) || busy === repo.id}
                      onClick={() => void toggleRepository(repo)}
                      title={canManage(repo) ? `Turn reviews ${repo.enabled ? "off" : "on"}` : "Admin or maintain access is required"}
                      aria-label={`${repo.enabled ? "Disable" : "Enable"} reviews for ${repo.full_name}`}
                    >
                      <i />{busy === repo.id && <span className="switch-spinner" />}
                    </button>
                  </td>
                  <td className="align-right">
                    <button
                      className="icon-button row-settings-button"
                      onClick={() => onNavigate(`#repo/${repo.id}`)}
                      aria-label={`Open ${repo.full_name} settings`}
                      title="Repository settings"
                    >
                      <Settings2 size={16} /><ArrowRight size={13} />
                    </button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
          {visible.length === 0 && (
            <EmptyState
              icon={<Search size={19} />}
              title={repositories.length ? "No repositories match" : "No repositories connected"}
              description={repositories.length ? "Try another search or filter." : "Install the MergeMind GitHub App on a repository to see it here."}
              action={repositories.length > 0 ? (
                <button className="text-button" onClick={() => { setQuery(""); setFilter("all"); }}>Clear filters</button>
              ) : undefined}
            />
          )}
        </div>
        <div className="table-footer">
          <span>Showing <strong>{visible.length}</strong> of <strong>{repositories.length}</strong> repositories</span>
          <span><span className="table-live-dot" /> Synced with GitHub</span>
        </div>
      </section>

      <div className="repository-help">
        <span className="help-icon"><Settings2 size={17} /></span>
        <div><strong>Fine-tune a repository</strong><span>Set severity thresholds, ignored paths, custom instructions, and check behavior.</span></div>
        <button className="text-button" onClick={() => onNavigate(`#repo/${repositories[0]?.id ?? ""}`)} disabled={!repositories.length}>
          <span>Configure</span><ArrowRight size={14} />
        </button>
      </div>
    </>
  );
}
