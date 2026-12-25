export type Outcome = "approved" | "needs_approval" | "declined" | "needs_receipt";

export interface Policy {
  version: number;
  categoryLimits: Record<string, number>;
  monthlyBudgets: Record<string, number>;
  blockedMerchants: string[];
  receiptRequiredCents: number;
}

export interface BudgetUse {
  category: string;
  budgetCents: number;
  spentCents: number;
}

export interface Decision {
  outcome: Outcome;
  receiptRequired: boolean;
  reasons: string[];
  policyVersion: number;
}

export interface Transaction {
  id: string;
  merchant: string;
  category: string;
  amountCents: number;
  currency: string;
  decision: Decision;
  ledgerEntryId: number | null;
  createdAt: string;
}

export interface LedgerEntry {
  id: number;
  source: string;
  account: string;
  amountCents: number;
  currency: string;
  reverses: number | null;
  createdAt: string;
}

export interface AuditEntry {
  id: number;
  actor: string;
  action: string;
  subject: string;
  detail: unknown;
  createdAt: string;
}

export type Role = "admin" | "approver" | "finance" | "operator";

export interface Person {
  id: string;
  roles: Role[];
}

// The token lasts for this tab only. Sending it in a header, not a cookie, means another site cannot use it.
const tokenKey = "spend-guard-token";

export function setToken(token: string | null) {
  if (token) sessionStorage.setItem(tokenKey, token);
  else sessionStorage.removeItem(tokenKey);
}

export const hasToken = () => sessionStorage.getItem(tokenKey) !== null;

export async function call<T>(method: string, path: string, body?: unknown): Promise<T> {
  const headers: Record<string, string> = { "Content-Type": "application/json" };
  const token = sessionStorage.getItem(tokenKey);
  if (token) headers.Authorization = `Bearer ${token}`;
  const res = await fetch(path, { method, headers, body: body === undefined ? undefined : JSON.stringify(body) });
  const data = await res.json();
  if (res.status === 401) window.dispatchEvent(new Event("signed-out"));
  if (!res.ok) throw new Error(data.error ?? `HTTP ${res.status}`);
  return data as T;
}

export function dollars(cents: number): string {
  const sign = cents < 0 ? "-" : "";
  return `${sign}$${(Math.abs(cents) / 100).toLocaleString("en-US", { minimumFractionDigits: 2, maximumFractionDigits: 2 })}`;
}

// Parses "12", "12.5" or "12.50" into integer cents without floating-point drift.
export function toCents(text: string): number | null {
  const m = /^\s*(\d+)(?:\.(\d{1,2}))?\s*$/.exec(text);
  if (!m) return null;
  return Number(m[1]) * 100 + Number((m[2] ?? "0").padEnd(2, "0"));
}

export const outcomeLabel: Record<Outcome, string> = {
  approved: "Approved",
  needs_approval: "Needs approval",
  declined: "Declined",
  needs_receipt: "Needs a readable receipt",
};
