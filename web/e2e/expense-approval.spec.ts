import { expect, test } from "@playwright/test";
import { signIn } from "./people";

test("a wrong token does not sign in", async ({ page }) => {
  await page.goto("/");
  await page.getByLabel("Access token").fill("sgp_wrong");
  await page.getByRole("button", { name: "Sign in" }).click();
  await expect(page.getByRole("alert")).toHaveText("Your token is unknown or has expired.");
  await expect(page.getByRole("button", { name: "Expenses" })).toHaveCount(0);
});

test("an over-limit expense waits for a manager and posts once approved", async ({ page }) => {
  await signIn(page, "dana");
  await page.getByRole("button", { name: "Expenses" }).click();
  await page.getByRole("button", { name: "Submit expense" }).click();

  const expense = page.getByTestId("expense");
  await expect(expense).toContainText("Waiting for manager");
  await expect(expense.locator("dd").first()).toHaveText(/^harborview inn$/i);
  await expect(expense).toContainText("$478.80 exceeds the lodging limit of $300.00");
  await expect(expense).toContainText("Nothing posted.");

  await expect(expense).toContainText("Someone else must decide on your expense.");
  await expect(page.getByRole("button", { name: "Approve" })).toHaveCount(0);

  await signIn(page, "manager");
  await page.getByRole("row").filter({ hasText: "$478.80" }).first().getByRole("button", { name: "Open" }).click();
  await page.getByLabel("Approval note").fill("conference hotel");
  await page.getByRole("button", { name: "Approve" }).click();

  await expect(expense).toContainText("Posted", { timeout: 15_000 });
  await expect(expense.getByRole("row")).toHaveCount(1);
  await expect(expense.getByRole("row")).toContainText("lodging");
  await expect(expense.getByRole("row")).toContainText("$478.80 USD");
  await expect(expense).toContainText("manager@example.test · expense.approved");
});
