import { useState } from "react";
import { createRoot } from "react-dom/client";
import { ExpensesPage } from "./ExpensesPage";
import { LedgerPage } from "./LedgerPage";
import { PolicyPage } from "./PolicyPage";
import { TransactionsPage } from "./TransactionsPage";
import "./styles.css";

const tabs = ["Policy", "Transactions", "Expenses", "Ledger & audit"] as const;
type Tab = (typeof tabs)[number];

function App() {
  const [tab, setTab] = useState<Tab>("Policy");
  const [actor, setActor] = useState("admin@example.test");
  return (
    <>
      <header>
        <h1>Spend Guard</h1>
        <nav>
          {tabs.map((t) => (
            <button key={t} type="button" aria-current={t === tab ? "page" : undefined} onClick={() => setTab(t)}>
              {t}
            </button>
          ))}
        </nav>
        <label className="actor">
          Acting as
          <input value={actor} onChange={(e) => setActor(e.target.value)} />
        </label>
      </header>
      <main>
        {tab === "Policy" && <PolicyPage actor={actor} />}
        {tab === "Transactions" && <TransactionsPage />}
        {tab === "Expenses" && <ExpensesPage actor={actor} />}
        {tab === "Ledger & audit" && <LedgerPage />}
      </main>
    </>
  );
}

createRoot(document.getElementById("root")!).render(<App />);
