import { useCallback, useEffect, useState, type FormEvent } from "react";
import { createRoot } from "react-dom/client";
import { call, hasToken, setToken, type Person, type Role } from "./api";
import { ExpensesPage } from "./ExpensesPage";
import { LedgerPage } from "./LedgerPage";
import { PolicyPage } from "./PolicyPage";
import { TransactionsPage } from "./TransactionsPage";
import "./styles.css";

// The server enforces these roles; the UI only hides what would be refused.
const tabs = [
  { name: "Policy", roles: ["admin"] },
  { name: "Transactions", roles: ["admin"] },
  { name: "Expenses", roles: [] },
  { name: "Ledger & audit", roles: ["admin", "finance"] },
] as const satisfies { name: string; roles: Role[] }[];

interface DemoPerson {
  name: string;
  does: string;
  token: string;
}

// Only the public demo serves this file (compose.demo.yaml). Everywhere else it is missing and nobody is offered.
const demoPeople = (): Promise<DemoPerson[]> =>
  fetch("/demo.json").then((res) => (res.ok ? res.json() : []), () => []);

function SignIn({ error, onToken }: { error: string; onToken: (token: string) => void }) {
  const [token, setDraft] = useState("");
  const [demo, setDemo] = useState<DemoPerson[]>([]);
  useEffect(() => {
    demoPeople().then(setDemo);
  }, []);
  // Reads the file again, because a reset since the page loaded replaced the tokens.
  const enter = async (shown: DemoPerson) => {
    const now = await demoPeople();
    onToken((now.find((p) => p.name === shown.name) ?? shown).token);
  };
  const submit = (e: FormEvent) => {
    e.preventDefault();
    onToken(token.trim());
  };
  return (
    <main>
      {demo.length > 0 && (
        <section>
          <h2>Try Spend Guard</h2>
          <p>Card spends and receipts are checked against company policy. The data is made up, and your changes are temporary.</p>
          <ul className="demo">
            {demo.map((p) => (
              <li key={p.name}>
                <button type="button" className="primary" onClick={() => enter(p)}>
                  Enter as {p.name}
                </button>
                <span className="muted">{p.does}</span>
              </li>
            ))}
          </ul>
        </section>
      )}
      <form onSubmit={submit}>
        <h2>Sign in</h2>
        <label className="stack">
          Access token
          <input type="password" autoComplete="off" value={token} onChange={(e) => setDraft(e.target.value)} />
        </label>
        <div className="actions">
          <button type="submit" className="primary" disabled={!token.trim()}>
            Sign in
          </button>
        </div>
        {error && (
          <p role="alert" className="error">
            {error}
          </p>
        )}
      </form>
    </main>
  );
}

function App() {
  const [me, setMe] = useState<Person | null>(null);
  const [error, setError] = useState("");
  const [tab, setTab] = useState("");

  const signOut = useCallback((reason: string) => {
    setToken(null);
    setMe(null);
    setError(reason);
  }, []);

  const load = useCallback(() => {
    call<Person>("GET", "/api/me")
      .then((p) => {
        setMe(p);
        setError("");
        setTab(tabs.find((t) => t.roles.some((r) => p.roles.includes(r)))?.name ?? "Expenses");
      })
      .catch((e) => setError((shown) => shown || e.message)); // keep the clearer message a 401 sets
  }, []);

  useEffect(() => {
    if (hasToken()) load();
    const expired = () => signOut("Your token is unknown or has expired.");
    window.addEventListener("signed-out", expired);
    return () => window.removeEventListener("signed-out", expired);
  }, [load, signOut]);

  if (!me) {
    return (
      <SignIn
        error={error}
        onToken={(token) => {
          setToken(token);
          load();
        }}
      />
    );
  }
  return (
    <>
      <header>
        <h1>Spend Guard</h1>
        <nav>
          {tabs
            .filter((t) => t.roles.length === 0 || t.roles.some((r) => me.roles.includes(r)))
            .map(({ name }) => (
              <button key={name} type="button" aria-current={name === tab ? "page" : undefined} onClick={() => setTab(name)}>
                {name}
              </button>
            ))}
        </nav>
        <span className="actor">
          <strong>{me.id}</strong>
          <button type="button" className="link" onClick={() => signOut("")}>
            Sign out
          </button>
        </span>
      </header>
      <main>
        {tab === "Policy" && <PolicyPage />}
        {tab === "Transactions" && <TransactionsPage />}
        {tab === "Expenses" && <ExpensesPage me={me} />}
        {tab === "Ledger & audit" && <LedgerPage />}
      </main>
    </>
  );
}

createRoot(document.getElementById("root")!).render(<App />);
