import type {
  Me,
  Page,
  Repository,
  RepositoryDetail,
  RunDetail,
  RunSummary,
  Usage,
} from "./types";

const apiBase = (import.meta.env.VITE_API_BASE_URL ?? "").replace(/\/$/, "");

export class ApiError extends Error {
  constructor(
    message: string,
    readonly status: number,
  ) {
    super(message);
    this.name = "ApiError";
  }
}

async function request<T>(path: string, init?: RequestInit): Promise<T> {
  const headers = new Headers(init?.headers);
  if (init?.body && !headers.has("Content-Type")) {
    headers.set("Content-Type", "application/json");
  }

  const response = await fetch(`${apiBase}${path}`, {
    ...init,
    headers,
    credentials: "include",
  });

  if (response.status === 204) {
    return undefined as T;
  }

  const payload: unknown = await response.json().catch(() => null);
  if (!response.ok) {
    const message =
      typeof payload === "object" &&
      payload !== null &&
      "error" in payload &&
      typeof payload.error === "string"
        ? payload.error
        : `Request failed (${response.status})`;
    throw new ApiError(message, response.status);
  }
  return payload as T;
}

export const api = {
  me: () => request<Me>("/api/v1/me"),
  repositories: (installationId?: number) =>
    request<Repository[]>(
      `/api/v1/repos${installationId ? `?installation_id=${installationId}` : ""}`,
    ),
  repository: (id: number) =>
    request<RepositoryDetail>(`/api/v1/repos/${id}`),
  updateRepository: (
    id: number,
    values: { enabled: boolean; settings?: Record<string, unknown> },
  ) =>
    request<RepositoryDetail>(`/api/v1/repos/${id}`, {
      method: "PATCH",
      body: JSON.stringify(values),
    }),
  runs: (repositoryId: number) =>
    request<Page<RunSummary>>(`/api/v1/repos/${repositoryId}/runs?limit=50`),
  run: (id: number, includeRejected = false) =>
    request<RunDetail>(
      `/api/v1/runs/${id}${includeRejected ? "?include_rejected=true" : ""}`,
    ),
  requestReview: (repositoryId: number, pullNumber: number) =>
    request<{ run_id: number }>(
      `/api/v1/repos/${repositoryId}/pulls/${pullNumber}/reviews`,
      { method: "POST" },
    ),
  usage: (installationId: number) =>
    request<Usage>(`/api/v1/installations/${installationId}/usage?months=6`),
  logout: () => request<void>("/auth/logout", { method: "POST" }),
};
