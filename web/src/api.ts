export type Outcome = "approved" | "needs_approval" | "declined" | "needs_receipt";

export interface Policy {
  version: number;
  categoryLimits: Record<string, number>;
  blockedMerchants: string[];
  receiptRequiredCents: number;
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

export async function call<T>(method: string, path: string, body?: unknown, actor?: string): Promise<T> {
  const headers: Record<string, string> = { "Content-Type": "application/json" };
  if (actor) headers["X-Actor"] = actor;
  const res = await fetch(path, { method, headers, body: body === undefined ? undefined : JSON.stringify(body) });
  const data = await res.json();
  if (!res.ok) throw new Error(data.error ?? `HTTP ${res.status}`);
  return data as T;
}

export function dollars(cents: number): string {
  const sign = cents < 0 ? "-" : "";
  return `${sign}$${(Math.abs(cents) / 100).toFixed(2)}`;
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
