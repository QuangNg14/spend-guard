import { useEffect, useState } from "react";
import { call, dollars, outcomeLabel, toCents, type Policy, type Transaction } from "./api";

export function DecisionCard({ t }: { t: Transaction }) {
  return (
    <div className={`decision ${t.decision.outcome}`} data-testid="decision">
      <strong>{outcomeLabel[t.decision.outcome]}</strong>
      {t.decision.receiptRequired && <span className="badge">Receipt required</span>}
      <span className="muted">
        {" "}
        {t.merchant} · {t.category} · {dollars(t.amountCents)} {t.currency} · policy v{t.decision.policyVersion}
        {t.ledgerEntryId !== null && ` · ledger #${t.ledgerEntryId}`}
      </span>
      <ul>
        {t.decision.reasons.map((r) => (
          <li key={r}>{r}</li>
        ))}
      </ul>
    </div>
  );
}

export function TransactionsPage() {
  const [categories, setCategories] = useState<string[]>([]);
  const [merchant, setMerchant] = useState("Blue Fern Cafe");
  const [category, setCategory] = useState("meals");
  const [amount, setAmount] = useState("40.00");
  const [currency, setCurrency] = useState("USD");
  const [result, setResult] = useState<Transaction | null>(null);
  const [error, setError] = useState("");
  const [recent, setRecent] = useState<Transaction[]>([]);

  const refresh = () => call<Transaction[]>("GET", "/api/transactions").then(setRecent);
  useEffect(() => {
    call<Policy>("GET", "/api/policy").then((p) => setCategories(Object.keys(p.categoryLimits).sort()));
    refresh();
  }, []);

  const submit = async () => {
    const amountCents = toCents(amount);
    if (amountCents === null || amountCents === 0) return setError("Amount must be a positive dollar amount");
    setError("");
    try {
      const t = await call<Transaction>("POST", "/api/transactions", {
        id: crypto.randomUUID(),
        merchant,
        category,
        amountCents,
        currency,
      });
      setResult(t);
      refresh();
    } catch (e) {
      setError((e as Error).message);
    }
  };

  return (
    <section>
      <h2>Simulate a card transaction</h2>
      <div className="grid">
        <label>
          Merchant
          <input value={merchant} onChange={(e) => setMerchant(e.target.value)} />
        </label>
        <label>
          Category
          <input list="categories" value={category} onChange={(e) => setCategory(e.target.value)} />
          <datalist id="categories">
            {categories.map((c) => (
              <option key={c} value={c} />
            ))}
          </datalist>
        </label>
        <label>
          Amount
          <input inputMode="decimal" value={amount} onChange={(e) => setAmount(e.target.value)} />
        </label>
        <label>
          Currency
          <input value={currency} maxLength={3} onChange={(e) => setCurrency(e.target.value.toUpperCase())} />
        </label>
      </div>
      <div className="actions">
        <button type="button" className="primary" onClick={submit}>
          Submit transaction
        </button>
      </div>
      {error && (
        <p role="alert" className="error">
          {error}
        </p>
      )}
      {result && <DecisionCard t={result} />}
      <h3>Recent decisions</h3>
      <table>
        <thead>
          <tr>
            <th>Merchant</th>
            <th>Category</th>
            <th className="num">Amount</th>
            <th>Outcome</th>
            <th>Policy</th>
            <th>Ledger</th>
          </tr>
        </thead>
        <tbody>
          {recent.map((t) => (
            <tr key={t.id}>
              <td>{t.merchant}</td>
              <td>{t.category}</td>
              <td className="num">
                {dollars(t.amountCents)} {t.currency}
              </td>
              <td>{outcomeLabel[t.decision.outcome]}</td>
              <td>v{t.decision.policyVersion}</td>
              <td>{t.ledgerEntryId ? `#${t.ledgerEntryId}` : "—"}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </section>
  );
}
