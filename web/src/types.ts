export interface User {
  id: number;
  login: string;
  avatar_url: string;
}

export interface Installation {
  id: number;
  account_login: string;
  account_type: "User" | "Organization";
  status: "active" | "suspended";
  repository_count: number;
}

export interface Me {
  user: User;
  installations: Installation[];
}

export interface Money {
  micro_usd: number;
  usd: string;
}

export interface PullRequestRef {
  number: number;
  title: string;
  author: string;
  state: string;
}

export interface RunSummary {
  id: number;
  pull_request?: PullRequestRef;
  head_sha: string;
  trigger: string;
  mode: string;
  status: string;
  status_reason: string;
  cost: Money;
  created_at: string;
  finished_at: string | null;
}

export interface Repository {
  id: number;
  installation_id: number;
  full_name: string;
  private: boolean;
  default_branch: string;
  enabled: boolean;
  permission: "read" | "write" | "admin";
  last_run: RunSummary | null;
}

export interface Settings {
  ignore_paths: string[];
  min_severity: "low" | "medium" | "high" | "critical";
  min_confidence: number;
  max_comments: number;
  instructions: string;
  fail_check_on: "none" | "low" | "medium" | "high" | "critical";
  post_summary_when_clean: boolean;
}

export interface RepositoryDetail extends Repository {
  settings: {
    values: Settings;
    sources: Record<string, "default" | "dashboard" | "file">;
    dashboard: Partial<Settings>;
    file: {
      status: "found" | "absent" | "invalid" | "unavailable";
      error?: string;
    };
  };
}

export interface Page<T> {
  items: T[];
  next_cursor: string | null;
}

export interface Finding {
  id: number;
  path: string;
  start_line: number;
  end_line: number;
  side: "LEFT" | "RIGHT";
  category: string;
  severity: string;
  confidence: number;
  title: string;
  body: string;
  suggestion: string;
  status: string;
  github_comment_id: number | null;
}

export interface RunDetail extends RunSummary {
  repository_id: number;
  model: string;
  prompt_version: string;
  tokens: { input: number; output: number };
  summary: string;
  github_review_id: number | null;
  started_at: string | null;
  findings: Finding[];
}

export interface UsagePeriod {
  period: string;
  limit: Money;
  spent: Money;
  reserved: Money;
  run_count: number;
}

export interface Usage {
  installation_id: number;
  current: UsagePeriod;
  history: UsagePeriod[];
}
