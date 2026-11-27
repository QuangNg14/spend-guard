import { useEffect, useState } from "react";
import { call, dollars, type AuditEntry, type LedgerEntry } from "./api";

export function LedgerPage() {
  const [ledger, setLedger] = useState<LedgerEntry[]>([]);
  const [trail, setTrail] = useState<AuditEntry[]>([]);
  useEffect(() => {
    call<LedgerEntry[]>("GET", "/api/ledger").then(setLedger);
    call<AuditEntry[]>("GET", "/api/audit").then(setTrail);
  }, []);

  return (
    <section>
      <h2>Ledger</h2>
      <p className="muted">Append-only. Corrections appear as a reversal plus a new entry, never as an edit.</p>
      <table>
        <thead>
          <tr>
            <th>#</th>
            <th>Source</th>
            <th>Account</th>
            <th className="num">Amount</th>
            <th>Reverses</th>
            <th>Posted</th>
          </tr>
        </thead>
        <tbody>
          {ledger.map((e) => (
            <tr key={e.id}>
              <td>{e.id}</td>
              <td>{e.source}</td>
              <td>{e.account}</td>
              <td className="num">
                {dollars(e.amountCents)} {e.currency}
              </td>
              <td>{e.reverses ? `#${e.reverses}` : ""}</td>
              <td>{new Date(e.createdAt).toLocaleString()}</td>
            </tr>
          ))}
        </tbody>
      </table>
      <h2>Audit log</h2>
      <table>
        <thead>
          <tr>
            <th>When</th>
            <th>Actor</th>
            <th>Action</th>
            <th>Subject</th>
            <th>Detail</th>
          </tr>
        </thead>
        <tbody>
          {trail.map((a) => (
            <tr key={a.id}>
              <td>{new Date(a.createdAt).toLocaleString()}</td>
              <td>{a.actor}</td>
              <td>{a.action}</td>
              <td>{a.subject}</td>
              <td>
                <details>
                  <summary>JSON</summary>
                  <pre>{JSON.stringify(a.detail, null, 2)}</pre>
                </details>
              </td>
            </tr>
          ))}
        </tbody>
      </table>
    </section>
  );
}
