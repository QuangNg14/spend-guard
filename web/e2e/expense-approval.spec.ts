import { expect, test } from "@playwright/test";

test("an over-limit expense waits for a manager and posts once approved", async ({ page }) => {
  await page.goto("/");
  await page.getByRole("button", { name: "Expenses" }).click();
  await page.getByRole("button", { name: "Submit expense" }).click();

  const expense = page.getByTestId("expense");
  await expect(expense).toContainText("Waiting for manager");
  await expect(expense.locator("dd").first()).toHaveText(/^harborview inn$/i);
  await expect(expense).toContainText("$478.80 exceeds the lodging limit of $300.00");
  await expect(expense).toContainText("Nothing posted.");

  await page.getByLabel("Acting as").fill("manager@example.test");
  await page.getByLabel("Approval note").fill("conference hotel");
  await page.getByRole("button", { name: "Approve as manager@example.test" }).click();

  await expect(expense).toContainText("Posted", { timeout: 15_000 });
  await expect(expense.getByRole("row")).toHaveCount(1);
  await expect(expense.getByRole("row")).toContainText("lodging");
  await expect(expense.getByRole("row")).toContainText("$478.80 USD");
  await expect(expense).toContainText("manager@example.test · expense.approved");
});
