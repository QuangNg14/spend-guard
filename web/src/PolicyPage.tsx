import { useEffect, useState } from "react";
import { call, dollars, toCents, type Policy } from "./api";

interface Draft {
  limits: { category: string; amount: string }[];
  blocked: string;
  receipt: string;
}

function toDraft(p: Policy): Draft {
  return {
    limits: Object.entries(p.categoryLimits)
      .sort(([a], [b]) => a.localeCompare(b))
      .map(([category, cents]) => ({ category, amount: (cents / 100).toFixed(2) })),
    blocked: p.blockedMerchants.join("\n"),
    receipt: (p.receiptRequiredCents / 100).toFixed(2),
  };
}

export function PolicyPage({ actor }: { actor: string }) {
  const [policy, setPolicy] = useState<Policy | null>(null);
  const [draft, setDraft] = useState<Draft | null>(null);
  const [newCategory, setNewCategory] = useState("");
  const [status, setStatus] = useState<{ ok: boolean; text: string } | null>(null);

  const load = async () => {
    const p = await call<Policy>("GET", "/api/policy");
    setPolicy(p);
    setDraft(toDraft(p));
  };
  useEffect(() => {
    load().catch((e) => setStatus({ ok: false, text: e.message }));
  }, []);

  if (!policy || !draft) return <p>Loading policy…</p>;

  const save = async () => {
    const categoryLimits: Record<string, number> = {};
    for (const { category, amount } of draft.limits) {
      const cents = toCents(amount);
      if (cents === null) return setStatus({ ok: false, text: `Limit for ${category} must be a dollar amount` });
      categoryLimits[category] = cents;
    }
    const receiptRequiredCents = toCents(draft.receipt);
    if (receiptRequiredCents === null) return setStatus({ ok: false, text: "Receipt threshold must be a dollar amount" });
    const blockedMerchants = draft.blocked.split("\n").map((m) => m.trim()).filter(Boolean);
    try {
      const saved = await call<Policy>(
        "PUT",
        "/api/policy",
        { baseVersion: policy.version, categoryLimits, blockedMerchants, receiptRequiredCents },
        actor,
      );
      setPolicy(saved);
      setDraft(toDraft(saved));
      setStatus({ ok: true, text: `Saved policy version ${saved.version}` });
    } catch (e) {
      setStatus({ ok: false, text: (e as Error).message });
    }
  };

  const setLimit = (i: number, amount: string) =>
    setDraft({ ...draft, limits: draft.limits.map((l, j) => (j === i ? { ...l, amount } : l)) });

  return (
    <section>
      <h2>
        Spend policy <span className="muted">version {policy.version}</span>
      </h2>
      <fieldset>
        <legend>Per-transaction category limits</legend>
        {draft.limits.map((l, i) => (
          <div className="row" key={l.category}>
            <label htmlFor={`limit-${l.category}`}>{l.category}</label>
            <span className="prefix">$</span>
            <input
              id={`limit-${l.category}`}
              aria-label={`Limit for ${l.category}`}
              inputMode="decimal"
              value={l.amount}
              onChange={(e) => setLimit(i, e.target.value)}
            />
            <button
              type="button"
              className="link"
              onClick={() => setDraft({ ...draft, limits: draft.limits.filter((_, j) => j !== i) })}
            >
              Remove
            </button>
          </div>
        ))}
        <div className="row">
          <input
            aria-label="New category"
            placeholder="new category"
            value={newCategory}
            onChange={(e) => setNewCategory(e.target.value.toLowerCase())}
          />
          <button
            type="button"
            disabled={!newCategory.trim() || draft.limits.some((l) => l.category === newCategory.trim())}
            onClick={() => {
              setDraft({ ...draft, limits: [...draft.limits, { category: newCategory.trim(), amount: "0.00" }] });
              setNewCategory("");
            }}
          >
            Add category
          </button>
        </div>
      </fieldset>
      <fieldset>
        <legend>Blocked merchants</legend>
        <label htmlFor="blocked">One merchant per line; matching ignores case.</label>
        <textarea
          id="blocked"
          aria-label="Blocked merchants"
          rows={4}
          value={draft.blocked}
          onChange={(e) => setDraft({ ...draft, blocked: e.target.value })}
        />
      </fieldset>
      <fieldset>
        <legend>Receipts</legend>
        <div className="row">
          <label htmlFor="receipt">Receipt required at or above</label>
          <span className="prefix">$</span>
          <input
            id="receipt"
            aria-label="Receipt threshold"
            inputMode="decimal"
            value={draft.receipt}
            onChange={(e) => setDraft({ ...draft, receipt: e.target.value })}
          />
        </div>
      </fieldset>
      <div className="actions">
        <button type="button" className="primary" onClick={save}>
          Save as version {policy.version + 1}
        </button>
        <button type="button" onClick={() => load().then(() => setStatus(null))}>
          Discard changes
        </button>
      </div>
      {status && (
        <p role="status" className={status.ok ? "ok" : "error"}>
          {status.text}
        </p>
      )}
      <p className="muted">
        Saving appends a new version. Decisions record the version they used, so earlier decisions keep their original
        rules. Current receipt threshold: {dollars(policy.receiptRequiredCents)}.
      </p>
    </section>
  );
}
