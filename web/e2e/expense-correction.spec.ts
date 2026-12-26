import { expect, type Locator, test } from "@playwright/test";
import { signIn } from "./people";

const missedTip = `HARBOR DELI
9 Market St, Seattle WA
Date: 2026-10-14  12:41
----------------------------------------
1 x Turkey club                    12.50
Subtotal                           12.50
Tax                                 1.06
TOTAL                              13.56

---- CUSTOMER COPY ----
VISA ****4242
TIP                                 2.71
AMOUNT CHARGED                     16.27`;

test("an operator corrects a mis-extracted total with a reversal and a new entry", async ({ page }) => {
  await signIn(page, "dana");
  await page.getByRole("button", { name: "Expenses" }).click();
  await page.getByLabel("Receipt text").fill(missedTip);
  await page.getByRole("button", { name: "Submit expense" }).click();

  const expense = page.getByTestId("expense");
  await expect(expense).toContainText("Posted");
  await expect(expense.getByRole("row")).toHaveCount(1);
  await expect(expense.getByRole("row")).toContainText("$13.56 USD");

  await signIn(page, "ops");
  await page.getByRole("row").filter({ hasText: "$13.56" }).first().getByRole("button", { name: "Open" }).click();
  // The form stays inside its panel.
  const edge = async (l: Locator) => l.evaluate((e) => e.getBoundingClientRect().right);
  expect(await edge(page.getByRole("group", { name: "Correct extracted fields" }))).toBeLessThan(await edge(expense));
  await page.getByLabel("Corrected amount").fill("16.27");
  await page.getByLabel("Reason").fill("tip on the customer copy was missed");
  await page.getByRole("button", { name: "Reverse and repost" }).click();

  const rows = expense.getByRole("row");
  await expect(rows).toHaveCount(3);
  await expect(rows.nth(0)).toContainText("$13.56 USD");
  await expect(rows.nth(1)).toContainText("-$13.56 USD");
  await expect(rows.nth(1)).toContainText("reverses #");
  await expect(rows.nth(2)).toContainText("$16.27 USD");
  await expect(expense).toContainText("ops@example.test · expense.corrected");
  await expect(expense.locator("dd").nth(3)).toHaveText("$16.27 USD");
});
