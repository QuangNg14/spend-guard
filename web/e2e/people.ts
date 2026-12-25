import { expect, type Page } from "@playwright/test";

// scripts/local.py issues these tokens before the specs run.
export const tokens: Record<string, string> = JSON.parse(process.env.E2E_TOKENS ?? "{}");

export async function signIn(page: Page, person: string) {
  await page.goto("/");
  const signOut = page.getByRole("button", { name: "Sign out" });
  const field = page.getByLabel("Access token");
  await expect(signOut.or(field)).toBeVisible();
  if (await signOut.isVisible()) await signOut.click();
  await field.fill(tokens[person]);
  await page.getByRole("button", { name: "Sign in" }).click();
  await expect(page.getByRole("banner").getByText(`${person}@example.test`, { exact: true })).toBeVisible();
}
