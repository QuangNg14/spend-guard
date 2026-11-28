import { expect, test, type Page } from "@playwright/test";

async function submit(page: Page, merchant: string, amount: string) {
  await page.getByRole("button", { name: "Transactions" }).click();
  await page.getByLabel("Merchant").fill(merchant);
  await page.getByLabel("Category").fill("meals");
  await page.getByLabel("Amount").fill(amount);
  await page.getByRole("button", { name: "Submit transaction" }).click();
  return page.getByTestId("decision");
}

test("an admin policy edit is enforced on the next transaction", async ({ page }) => {
  await page.goto("/");
  await expect(page.getByRole("heading", { name: "Spend policy version 1" })).toBeVisible();

  let decision = await submit(page, "Blue Fern Cafe", "40.00");
  await expect(decision).toContainText("Approved");
  await expect(decision).toContainText("Receipt required");
  await expect(decision).toContainText(/policy v1 · ledger #\d+/);

  await page.getByRole("button", { name: "Policy" }).click();
  await page.getByLabel("Limit for meals").fill("30.00");
  await page.getByLabel("Blocked merchants").fill("Blue Fern Cafe");
  await page.getByLabel("Receipt threshold").fill("50.00");
  await page.getByRole("button", { name: "Save as version 2" }).click();
  await expect(page.getByRole("status")).toHaveText("Saved policy version 2");

  decision = await submit(page, "blue fern cafe", "20.00");
  await expect(decision).toContainText("Declined");
  await expect(decision).toContainText('merchant "blue fern cafe" is blocked');
  await expect(decision).toContainText("policy v2");
  await expect(decision).not.toContainText("ledger #");

  decision = await submit(page, "Harbor Deli", "40.00");
  await expect(decision).toContainText("Needs approval");
  await expect(decision).toContainText("$40.00 exceeds the meals limit of $30.00");
  await expect(decision).not.toContainText("Receipt required");

  await page.getByRole("button", { name: "Ledger & audit" }).click();
  const audit = page.getByRole("row").filter({ hasText: "policy.update" });
  await expect(audit).toHaveCount(1);
  await expect(audit).toContainText("admin@example.test");
  await expect(page.getByRole("row").filter({ hasText: "card:" })).toHaveCount(1);
});
