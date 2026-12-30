import { useCallback, useEffect, useMemo, useState } from "react";
import type { ReactNode } from "react";
import {
  Activity,
  BookOpenCheck,
  ChevronDown,
  CircleDollarSign,
  Command,
  Github,
  LayoutDashboard,
  LogOut,
  Menu,
  RefreshCw,
  ShieldCheck,
  X,
} from "lucide-react";
import { ApiError, api } from "./api";
import { EmptyState, shortMoney, StatusPill } from "./components";
import OverviewPage from "./OverviewPage";
import RepositoriesPage from "./RepositoriesPage";
import RepositoryPage from "./RepositoryPage";
import RunPage from "./RunPage";
import type { Installation, Me, Repository, Usage } from "./types";

type Route =
  | { page: "overview" }
  | { page: "repositories" }
  | { page: "usage" }
  | { page: "repository"; id: number }
  | { page: "run"; id: number };

function readRoute(): Route {
  const parts = window.location.hash.replace(/^#\/?/, "").split("/");
  if (parts[0] === "repo" && Number(parts[1]) > 0) {
    return { page: "repository", id: Number(parts[1]) };
  }
  if (parts[0] === "run" && Number(parts[1]) > 0) {
    return { page: "run", id: Number(parts[1]) };
  }
  if (parts[0] === "repositories" || parts[0] === "usage") {
    return { page: parts[0] };
  }
  return { page: "overview" };
}

function navigate(path: string) {
  window.location.hash = path;
}

export default function App() {
  const [route, setRoute] = useState<Route>(readRoute);
  const [me, setMe] = useState<Me | null>(null);
  const [repositories, setRepositories] = useState<Repository[]>([]);
  const [usages, setUsages] = useState<Usage[]>([]);
  const [selectedInstallation, setSelectedInstallation] = useState("all");
  const [loading, setLoading] = useState(true);
  const [refreshing, setRefreshing] = useState(false);
  const [error, setError] = useState("");
  const [loginError, setLoginError] = useState("");
  const [mobileNavOpen, setMobileNavOpen] = useState(false);

  useEffect(() => {
    const updateRoute = () => setRoute(readRoute());
    window.addEventListener("hashchange", updateRoute);
    return () => window.removeEventListener("hashchange", updateRoute);
  }, []);

  useEffect(() => {
    const message = new URLSearchParams(window.location.search).get("login_error");
    if (message) setLoginError(message);
  }, []);

  useEffect(() => {
    api
      .me()
      .then(setMe)
      .catch((cause: unknown) => {
        if (cause instanceof ApiError && cause.status === 401) return;
        setError(messageForError(cause));
      })
      .finally(() => setLoading(false));
  }, []);

  const loadWorkspace = useCallback(
    async (quiet = false) => {
      if (!me) return;
      if (quiet) setRefreshing(true);
      else setLoading(true);
      setError("");

      const installationId =
        selectedInstallation === "all" ? undefined : Number(selectedInstallation);
      try {
        const [repos, usageResults] = await Promise.all([
          api.repositories(installationId),
          Promise.allSettled(
            me.installations
              .filter(
                (installation) =>
                  !installationId || installation.id === installationId,
              )
              .map((installation) => api.usage(installation.id)),
          ),
        ]);
        setRepositories(repos);
        setUsages(
          usageResults.flatMap((result) =>
            result.status === "fulfilled" ? [result.value] : [],
          ),
        );
        const usageFailure = usageResults.find(
          (result) => result.status === "rejected",
        );
        if (usageFailure?.status === "rejected") {
          setError(`Could not load AI usage: ${messageForError(usageFailure.reason)}`);
        }
      } catch (cause) {
        setError(messageForError(cause));
      } finally {
        setLoading(false);
        setRefreshing(false);
      }
    },
    [me, selectedInstallation],
  );

  useEffect(() => {
    if (me) void loadWorkspace();
  }, [me, loadWorkspace]);

  const currentInstallations = useMemo(
    () =>
      selectedInstallation === "all"
        ? me?.installations ?? []
        : (me?.installations.filter(
            (installation) => installation.id === Number(selectedInstallation),
          ) ?? []),
    [me, selectedInstallation],
  );

  const onNavigate = (path: string) => {
    setMobileNavOpen(false);
    navigate(path);
  };

  const logout = async () => {
    try {
      await api.logout();
      setMe(null);
    } catch (cause) {
      setError(messageForError(cause));
    }
  };

  if (loading && !me) {
    return (
      <div className="boot-screen">
        <div className="brand-mark brand-mark-large">
          <BookOpenCheck size={24} />
        </div>
        <span className="loading-label">Preparing your workspace</span>
      </div>
    );
  }

  if (!me) {
    return (
      <main className="login-screen">
        <div className="login-card">
          <div className="brand-lockup">
            <div className="brand-mark brand-mark-large">
              <BookOpenCheck size={24} />
            </div>
            <span>MergeMind</span>
          </div>
          <div className="login-art" aria-hidden="true">
            <div className="orbit orbit-one" />
            <div className="orbit orbit-two" />
            <div className="login-code-card">
              <span className="code-dots"><i /><i /><i /></span>
              <span className="code-row code-row-short" />
              <span className="code-row" />
              <span className="code-row code-row-medium" />
              <span className="code-row code-row-short" />
              <span className="code-check"><ShieldCheck size={19} /> review ready</span>
            </div>
            <div className="login-spark spark-one">✦</div>
            <div className="login-spark spark-two">✳</div>
          </div>
          <div className="login-copy">
            <div className="eyebrow">AI code review, in your flow</div>
            <h1>Ship with<br />more confidence.</h1>
            <p>
              Thoughtful pull request reviews, clear findings, and control over
              what gets reviewed.
            </p>
            {loginError && (
              <div className="error-banner login-error">
                GitHub sign-in did not complete: {loginError}
              </div>
            )}
            {error && <div className="error-banner login-error">{error}</div>}
            <a className="button button-primary login-button" href="/auth/github/login">
              <Github size={17} /> Continue with GitHub
            </a>
            <div className="login-footnote">
              <ShieldCheck size={14} /> Your GitHub permissions stay in control
            </div>
          </div>
        </div>
      </main>
    );
  }

  const title =
    route.page === "overview"
      ? "Overview"
      : route.page === "repositories"
        ? "Repositories"
        : route.page === "usage"
          ? "Usage"
          : route.page === "repository"
            ? "Repository"
            : "Review details";

  return (
    <div className="app-shell">
      {mobileNavOpen && (
        <button
          className="mobile-backdrop"
          aria-label="Close navigation"
          onClick={() => setMobileNavOpen(false)}
        />
      )}
      <aside className={`sidebar ${mobileNavOpen ? "sidebar-open" : ""}`}>
        <div className="sidebar-brand">
          <div className="brand-mark"><BookOpenCheck size={19} /></div>
          <span>MergeMind</span>
          <span className="brand-beta">BETA</span>
          <button className="icon-button mobile-close" onClick={() => setMobileNavOpen(false)} aria-label="Close menu">
            <X size={19} />
          </button>
        </div>

        <div className="workspace-label">WORKSPACE</div>
        <label className="workspace-select-wrap">
          <span className="workspace-avatar">
            {currentInstallations.length === 1
              ? currentInstallations[0]?.account_login.slice(0, 1).toUpperCase() ?? <Command size={15} />
              : <Command size={15} />}
          </span>
          <select
            aria-label="Filter by GitHub installation"
            value={selectedInstallation}
            onChange={(event) => setSelectedInstallation(event.target.value)}
          >
            <option value="all">All workspaces</option>
            {(me.installations ?? []).map((installation) => (
              <option key={installation.id} value={installation.id}>
                {installation.account_login}
              </option>
            ))}
          </select>
          <ChevronDown size={14} className="select-chevron" />
        </label>

        <nav className="sidebar-nav" aria-label="Main navigation">
          <div className="workspace-label nav-label">MENU</div>
          <NavLink
            active={route.page === "overview"}
            icon={<LayoutDashboard size={17} />}
            onClick={() => onNavigate("#overview")}
          >
            Overview
          </NavLink>
          <NavLink
            active={route.page === "repositories" || route.page === "repository"}
            icon={<Github size={17} />}
            onClick={() => onNavigate("#repositories")}
            count={repositories.length}
          >
            Repositories
          </NavLink>
          <NavLink
            active={route.page === "usage"}
            icon={<CircleDollarSign size={17} />}
            onClick={() => onNavigate("#usage")}
          >
            AI usage
          </NavLink>
        </nav>

        <div className="sidebar-bottom">
          <div className="sidebar-tip">
            <div className="tip-icon"><ShieldCheck size={17} /></div>
            <strong>Reviews that fit your team</strong>
            <span>Manage review rules per repository.</span>
            <button onClick={() => onNavigate("#repositories")}>
              Explore settings <span aria-hidden="true">→</span>
            </button>
          </div>
          <div className="profile-row">
            {me.user.avatar_url ? (
              <img src={me.user.avatar_url} alt="" className="avatar" />
            ) : (
              <span className="avatar avatar-fallback">{me.user.login.slice(0, 1)}</span>
            )}
            <div className="profile-details">
              <strong>{me.user.login}</strong>
              <span>GitHub account</span>
            </div>
            <button className="icon-button profile-logout" onClick={() => void logout()} aria-label="Sign out" title="Sign out">
              <LogOut size={16} />
            </button>
          </div>
        </div>
      </aside>

      <main className="main-area">
        <header className="topbar">
          <div className="topbar-left">
            <button
              className="icon-button mobile-menu"
              onClick={() => setMobileNavOpen(true)}
              aria-label="Open menu"
            >
              <Menu size={19} />
            </button>
            <div className="breadcrumb">
              <span>Workspace</span><span className="breadcrumb-slash">/</span><strong>{title}</strong>
            </div>
          </div>
          <div className="topbar-actions">
            <div className="connection-indicator">
              <span className="connection-dot" /> GitHub connected
            </div>
            <button
              className="button button-secondary refresh-button"
              onClick={() => void loadWorkspace(true)}
              disabled={refreshing}
            >
              <RefreshCw size={15} className={refreshing ? "spin" : ""} />
              <span>Refresh</span>
            </button>
          </div>
        </header>

        <div className="page-content">
          {error && (
            <div className="error-banner">
              <span>{error}</span>
              <button className="icon-button" onClick={() => void loadWorkspace(true)} aria-label="Retry">
                <RefreshCw size={15} />
              </button>
            </div>
          )}
          {loading ? (
            <div className="page-loading">
              <div className="spinner" />
              <span>Loading your workspace…</span>
            </div>
          ) : route.page === "overview" ? (
            <OverviewPage
              me={me}
              repositories={repositories}
              usages={usages}
              installations={currentInstallations}
              onNavigate={onNavigate}
            />
          ) : route.page === "repositories" ? (
            <RepositoriesPage
              repositories={repositories}
              onNavigate={onNavigate}
              onUpdate={(repo) =>
                setRepositories((current) =>
                  current.map((item) => (item.id === repo.id ? repo : item)),
                )
              }
            />
          ) : route.page === "usage" ? (
            <UsagePage usages={usages} installations={currentInstallations} />
          ) : route.page === "repository" ? (
            <RepositoryPage
              id={route.id}
              onNavigate={onNavigate}
              onUpdated={(repo) =>
                setRepositories((current) =>
                  current.map((item) => (item.id === repo.id ? repo : item)),
                )
              }
            />
          ) : (
            <RunPage id={route.id} onNavigate={onNavigate} />
          )}
        </div>
        <footer className="app-footer">
          <span>MergeMind · AI-assisted reviews, human decisions.</span>
          <span className={error ? "footer-connection-error" : ""}>
            <Activity size={13} /> {error ? "Connection issue" : "Workspace connected"}
          </span>
        </footer>
      </main>
    </div>
  );
}

function NavLink({
  active,
  icon,
  children,
  onClick,
  count,
}: {
  active: boolean;
  icon: ReactNode;
  children: ReactNode;
  onClick: () => void;
  count?: number;
}) {
  return (
    <button className={`nav-link ${active ? "nav-link-active" : ""}`} onClick={onClick}>
      {icon}<span>{children}</span>
      {count !== undefined && <span className="nav-count">{count}</span>}
    </button>
  );
}

function UsagePage({
  usages,
  installations,
}: {
  usages: Usage[];
  installations: Installation[];
}) {
  const current = aggregateCurrent(usages);
  const history = aggregateHistory(usages);
  const max = Math.max(1, ...history.map((item) => Number(item.spent.usd)));
  const percent = current.limit.micro_usd
    ? Math.min(100, (current.spent.micro_usd + current.reserved.micro_usd) / current.limit.micro_usd * 100)
    : 0;

  return (
    <>
      <div className="page-heading">
        <div>
          <div className="eyebrow">COST CONTROL</div>
          <h1>AI usage</h1>
          <p>Keep an eye on review activity and your monthly AI budget.</p>
        </div>
      </div>
      <section className="usage-summary-grid">
        <div className="panel usage-main-card">
          <div className="section-topline">
            <div>
              <span className="panel-label">CURRENT MONTH</span>
              <h2>{current.period || "This month"}</h2>
            </div>
            <span className="stat-icon stat-icon-violet"><CircleDollarSign size={18} /></span>
          </div>
          <div className="usage-big-number">{current.spent.usd}<span> USD</span></div>
          <div className="usage-caption">spent of {current.limit.usd} USD budget</div>
          <div className="budget-track"><span style={{ width: `${percent}%` }} /></div>
          <div className="budget-legend">
            <span><i className="legend-dot legend-spent" /> Spent</span>
            <span><i className="legend-dot legend-reserved" /> {current.reserved.usd} reserved</span>
            <span>{percent.toFixed(0)}% used</span>
          </div>
        </div>
        <div className="panel usage-stat-card">
          <span className="panel-label">REVIEW RUNS</span>
          <div className="usage-stat-number">{current.run_count}</div>
          <p>runs this month</p>
          <div className="usage-stat-note"><Activity size={15} /> Across {installations.length} {installations.length === 1 ? "workspace" : "workspaces"}</div>
        </div>
        <div className="panel usage-stat-card">
          <span className="panel-label">BUDGET REMAINING</span>
          <div className="usage-stat-number">
            {shortMoney(Math.max(0, current.limit.micro_usd - current.spent.micro_usd - current.reserved.micro_usd) / 1_000_000)}
          </div>
          <p>including active reservations</p>
          <div className="usage-stat-note"><ShieldCheck size={15} /> Budget guard is on</div>
        </div>
      </section>
      <section className="panel chart-panel">
        <div className="section-heading">
          <div><h2>Monthly spend</h2><p>AI review costs over the last six months</p></div>
          <span className="chart-key"><i /> Spend</span>
        </div>
        <UsageChart history={history} max={max} />
      </section>
      <section className="panel workspace-usage-panel">
        <div className="section-heading">
          <div><h2>Connected workspaces</h2><p>Usage and review limits are managed per installation.</p></div>
        </div>
        {installations.length === 0 ? (
          <EmptyState title="No workspaces yet" description="Install the MergeMind GitHub App to connect a workspace." />
        ) : (
          <div className="workspace-usage-list">
            {installations.map((installation) => {
              const usage = usages.find((item) => item.installation_id === installation.id)?.current;
              const spent = Number(usage?.spent.usd ?? 0);
              const limit = Number(usage?.limit.usd ?? 0);
              const usagePercent = limit > 0 ? Math.min(100, spent / limit * 100) : 0;
              return (
                <div className="workspace-usage-row" key={installation.id}>
                  <span className="workspace-avatar usage-avatar">{installation.account_login.slice(0, 1).toUpperCase()}</span>
                  <div className="workspace-usage-name"><strong>{installation.account_login}</strong><span>{installation.repository_count} repositories</span></div>
                  <div className="workspace-usage-bar"><div className="budget-track"><span style={{ width: `${usagePercent}%` }} /></div></div>
                  <div className="workspace-usage-cost"><strong>{shortMoney(usage?.spent.usd)}</strong><span>of {shortMoney(usage?.limit.usd)}</span></div>
                  <StatusPill status={installation.status} />
                </div>
              );
            })}
          </div>
        )}
      </section>
    </>
  );
}

function UsageChart({ history, max }: { history: UsagePeriodView[]; max: number }) {
  return (
    <div className="usage-chart" role="img" aria-label="Monthly AI spend bar chart">
      {history.map((item) => {
        const amount = Number(item.spent.usd);
        const height = amount === 0 ? 2 : Math.max(5, amount / max * 100);
        return (
          <div className="chart-column" key={item.period}>
            <div className="chart-bar-wrap">
              <span className="chart-tooltip">{shortMoney(item.spent.usd)}</span>
              <div className="chart-bar" style={{ height: `${height}%` }} />
            </div>
            <span className="chart-month">{monthLabel(item.period)}</span>
          </div>
        );
      })}
    </div>
  );
}

type UsagePeriodView = {
  period: string;
  spent: { micro_usd: number; usd: string };
};

function aggregateCurrent(usages: Usage[]) {
  const rows = usages.map((item) => item.current);
  const sum = (pick: "limit" | "spent" | "reserved") =>
    rows.reduce((total, item) => total + (item[pick]?.micro_usd ?? 0), 0);
  const money = (micro: number) => ({
    micro_usd: micro,
    usd: (micro / 1_000_000).toFixed(2),
  });
  return {
    period: rows[0]?.period,
    limit: money(sum("limit")),
    spent: money(sum("spent")),
    reserved: money(sum("reserved")),
    run_count: rows.reduce((total, item) => total + item.run_count, 0),
  };
}

function aggregateHistory(usages: Usage[]): UsagePeriodView[] {
  const periods = new Map<string, number>();
  for (const usage of usages) {
    for (const item of usage.history) {
      periods.set(item.period, (periods.get(item.period) ?? 0) + item.spent.micro_usd);
    }
  }
  const now = new Date();
  return Array.from({ length: 6 }, (_, index) => {
    const date = new Date(now.getFullYear(), now.getMonth() - 5 + index, 1);
    const period = `${date.getFullYear()}-${String(date.getMonth() + 1).padStart(2, "0")}`;
    const micro = periods.get(period) ?? 0;
    return {
      period,
      spent: { micro_usd: micro, usd: (micro / 1_000_000).toFixed(2) },
    };
  });
}

function monthLabel(value: string) {
  const date = new Date(`${value}-01T00:00:00`);
  return Number.isNaN(date.getTime())
    ? value
    : new Intl.DateTimeFormat(undefined, { month: "short" }).format(date);
}

function messageForError(error: unknown) {
  return error instanceof Error ? error.message : "Something went wrong. Please try again.";
}
