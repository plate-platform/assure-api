import { test, expect } from '@playwright/test';
import { faker } from '@faker-js/faker';
import { v4 as uuidv4 } from 'uuid';

const LOGIN_URL = 'https://myapp.com/login';

test.describe('UI Login Tests', () => {
  test.beforeEach(async ({ page }) => {
    await page.goto(LOGIN_URL);
    await page.waitForSelector('#login-form');
  });

  test('should login with valid credentials', async ({ page }) => {
    await page.getByTestId('email-input').fill('admin@example.com');
    await page.getByTestId('password-input').fill(process.env.TEST_PASSWORD);
    await page.getByRole('button', { name: 'Sign In' }).click();
    await expect(page.getByText('Dashboard')).toBeVisible();
  });

  test('should show error for invalid email', async ({ page }) => {
    const randomEmail = faker.internet.email();
    await page.locator('#email').fill(randomEmail);
    await page.locator('#password').fill('wrong-password');
    await page.locator('button[type="submit"]').click();
    await expect(page.locator('.error-message')).toContainText('Invalid credentials');
  });

  test('should handle dynamic form data', async ({ page }) => {
    const sessionId = uuidv4();
    const timestamp = Date.now();
    const username = `user-${timestamp}`;
    await page.getByPlaceholder('Enter username').fill(username);
    await page.getByLabel('Remember me').check();
    await page.screenshot({ path: `screenshots/${sessionId}.png` });
  });
});
