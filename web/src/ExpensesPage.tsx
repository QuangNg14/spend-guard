import { useEffect, useState } from "react";
import { call, dollars, outcomeLabel, toCents, type AuditEntry, type Decision, type LedgerEntry, type Person, type Role } from "./api";

interface Fields {
  merchant: string;
  date: string;
  currency: string;
  totalCents: number;
}

interface Expense {
  id: string;
  employee: string;
  status: string;
  fields: Fields | null;
  explanation: string;
  category: string;
  decision: Decision | null;
  createdAt: string;
}

interface ExpenseDetail extends Expense {
  receiptText: string;
  ledger: LedgerEntry[];
  audit: AuditEntry[];
}

const sample = `HARBORVIEW INN
88 Pier Street, Seattle WA
Date: 2026-10-14
Room (2 nights)            420.00
Occupancy tax               58.80
TOTAL                  USD 478.80
VISA ****4242`;

const statusLabel: Record<string, string> = {
  submitted: "Extracting",
  needs_approval: "Waiting for manager",
  escalated: "Escalated to finance",
  approved: "Approved, posting",
  rejected: "Rejected",
  declined: "Declined",
  posted: "Posted",
  reversed: "Reversed",
  needs_receipt: "Receipt unreadable, needs a person",
};

export function ExpensesPage({ me }: { me: Person }) {
  const [text, setText] = useState(sample);
  const [list, setList] = useState<Expense[]>([]);
  const [selected, setSelected] = useState<string | null>(null);
  const [error, setError] = useState("");

  const refresh = () =>
    call<Expense[]>("GET", "/api/expenses")
      .then(setList)
      .catch((e) => setError(e.message));
  useEffect(() => {
    refresh();
    const timer = setInterval(refresh, 1500);
    return () => clearInterval(timer);
  }, []);

  const submit = async () => {
    setError("");
    try {
      const e = await call<Expense>("POST", "/api/expenses", { id: crypto.randomUUID(), receiptText: text });
      setSelected(e.id);
      refresh();
    } catch (e) {
      setError((e as Error).message);
    }
  };

  return (
    <section>
      <h2>Submit an expense</h2>
      <textarea aria-label="Receipt text" rows={9} value={text} onChange={(e) => setText(e.target.value)} />
      <div className="actions">
        <button type="button" className="primary" onClick={submit}>
          Submit expense
        </button>
      </div>
      {error && (
        <p role="alert" className="error">
          {error}
        </p>
      )}
      <h3>Expenses</h3>
      <table>
        <thead>
          <tr>
            <th>Employee</th>
            <th>Merchant</th>
            <th className="num">Amount</th>
            <th>Status</th>
            <th></th>
          </tr>
        </thead>
        <tbody>
          {list.map((e) => (
            <tr key={e.id}>
              <td>{e.employee}</td>
              <td>{e.fields?.merchant ?? "…"}</td>
              <td className="num">{e.fields ? `${dollars(e.fields.totalCents)} ${e.fields.currency}` : "…"}</td>
              <td>{statusLabel[e.status] ?? e.status}</td>
              <td>
                <button type="button" className="link" onClick={() => setSelected(e.id)}>
                  Open
                </button>
              </td>
            </tr>
          ))}
        </tbody>
      </table>
      {selected && <ExpenseView id={selected} me={me} status={list.find((e) => e.id === selected)?.status} />}
    </section>
  );
}

function CorrectionForm({ id, fields, onDone }: { id: string; fields: Fields; onDone: () => void }) {
  const [merchant, setMerchant] = useState(fields.merchant);
  const [date, setDate] = useState(fields.date);
  const [currency, setCurrency] = useState(fields.currency);
  const [amount, setAmount] = useState((fields.totalCents / 100).toFixed(2));
  const [reason, setReason] = useState("");
  const [error, setError] = useState("");

  const submit = async () => {
    const totalCents = toCents(amount);
    if (totalCents === null || totalCents === 0) return setError("Amount must be a positive dollar amount");
    setError("");
    try {
      await call("POST", `/api/expenses/${id}/corrections`, {
        id: crypto.randomUUID(),
        fields: { merchant, date, currency, totalCents },
        reason,
      });
      onDone();
    } catch (err) {
      setError((err as Error).message);
    }
  };

  return (
    <fieldset className="correction">
      <legend>Correct extracted fields</legend>
      <div className="grid">
        <label>
          Merchant
          <input value={merchant} onChange={(e) => setMerchant(e.target.value)} />
        </label>
        <label>
          Date
          <input placeholder="YYYY-MM-DD" value={date} onChange={(e) => setDate(e.target.value)} />
        </label>
        <label>
          Currency
          <input value={currency} maxLength={3} onChange={(e) => setCurrency(e.target.value.toUpperCase())} />
        </label>
        <label>
          Corrected amount
          <input inputMode="decimal" value={amount} onChange={(e) => setAmount(e.target.value)} />
        </label>
      </div>
      <label className="stack">
        Reason
        <input value={reason} onChange={(e) => setReason(e.target.value)} />
      </label>
      <div className="actions">
        <button type="button" onClick={submit}>
          Reverse and repost
        </button>
      </div>
      <p className="muted">
        The posted entry is never edited: a reversal cancels it and a corrected entry is posted if the corrected expense is
        still within policy.
      </p>
      {error && <p className="error">{error}</p>}
    </fieldset>
  );
}

function ExpenseView({ id, me, status }: { id: string; me: Person; status?: string }) {
  const [e, setE] = useState<ExpenseDetail | null>(null);
  const [note, setNote] = useState("");
  const [error, setError] = useState("");
  const load = () => call<ExpenseDetail>("GET", `/api/expenses/${id}`).then(setE);
  useEffect(() => {
    load();
  }, [id, status]);
  if (!e) return null;

  const decide = async (approved: boolean) => {
    setError("");
    try {
      await call("POST", `/api/expenses/${id}/approval`, { approved, note });
    } catch (err) {
      setError((err as Error).message);
    }
  };
  const own = e.employee.trim().toLowerCase() === me.id;
  const decider: Role | null = e.status === "needs_approval" ? "approver" : e.status === "escalated" ? "finance" : null;

  return (
    <div className="panel" data-testid="expense">
      <h3>
        Expense <span className="muted">{e.id.slice(0, 8)}</span> · {statusLabel[e.status] ?? e.status}
      </h3>
      <div className="two">
        <pre className="receipt">{e.receiptText}</pre>
        <div>
          {e.fields && (
            <dl>
              <dt>Merchant</dt>
              <dd>{e.fields.merchant || "not found"}</dd>
              <dt>Category</dt>
              <dd>{e.category || "unknown"}</dd>
              <dt>Date</dt>
              <dd>{e.fields.date || "none on receipt"}</dd>
              <dt>Amount</dt>
              <dd>
                {dollars(e.fields.totalCents)} {e.fields.currency}
              </dd>
              <dt>Original extraction note</dt>
              <dd>
                {e.explanation}
                <div className="muted">Written by the extractor at submission; not used for the decision.</div>
              </dd>
            </dl>
          )}
          {e.decision && (
            <div className={`decision ${e.decision.outcome}`}>
              <strong>{outcomeLabel[e.decision.outcome]}</strong>
              <span className="muted"> · why, from policy v{e.decision.policyVersion}:</span>
              <ul>
                {e.decision.reasons.map((r) => (
                  <li key={r}>{r}</li>
                ))}
              </ul>
            </div>
          )}
          {decider && own && <p className="muted">Someone else must decide on your expense.</p>}
          {decider && !own && me.roles.includes(decider) && (
            <div className="actions">
              <input aria-label="Approval note" placeholder="note" value={note} onChange={(ev) => setNote(ev.target.value)} />
              <button type="button" className="primary" onClick={() => decide(true)}>
                Approve
              </button>
              <button type="button" onClick={() => decide(false)}>
                Reject
              </button>
            </div>
          )}
          {error && <p className="error">{error}</p>}
          {e.status === "posted" && e.fields && !own && me.roles.includes("operator") && (
            <CorrectionForm key={e.ledger.length} id={id} fields={e.fields} onDone={load} />
          )}
        </div>
      </div>
      <h4>Ledger entries</h4>
      <table>
        <tbody>
          {e.ledger.map((l) => (
            <tr key={l.id}>
              <td>#{l.id}</td>
              <td>{l.account}</td>
              <td className="num">
                {dollars(l.amountCents)} {l.currency}
              </td>
              <td>{l.reverses ? `reverses #${l.reverses}` : ""}</td>
            </tr>
          ))}
          {e.ledger.length === 0 && (
            <tr>
              <td className="muted">Nothing posted.</td>
            </tr>
          )}
        </tbody>
      </table>
      <h4>Audit trail</h4>
      <ul className="trail">
        {e.audit.map((a) => (
          <li key={a.id}>
            {new Date(a.createdAt).toLocaleTimeString()} · {a.actor} · {a.action}
          </li>
        ))}
      </ul>
    </div>
  );
}
