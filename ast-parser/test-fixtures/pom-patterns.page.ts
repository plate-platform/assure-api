import { Page, Locator } from '@playwright/test';

// ── Pattern 1: Chained field initialization ────────────────────
export class CheckoutPage {
  readonly form = this.page.locator('[data-testid=checkout-form]');
  readonly email = this.form.getByTestId('email');
  readonly submitBtn = this.form.getByRole('button', { name: 'Submit' });

  constructor(private page: Page) {}

  async fillEmail(address: string) {
    await this.email.fill(address);
  }

  async submit() {
    await this.submitBtn.click();
  }

  async completeCheckout(address: string) {
    await this.fillEmail(address);
    await this.submit();
  }
}

// ── Pattern 2: Getter-based locators ───────────────────────────
export class LoginPage {
  constructor(private page: Page) {}

  get usernameInput() {
    return this.page.getByTestId('username');
  }

  get passwordInput() {
    return this.page.getByPlaceholder('Enter password');
  }

  get signInButton() {
    return this.page.getByRole('button', { name: 'Sign In' });
  }

  async login(user: string, pass: string) {
    await this.usernameInput.fill(user);
    await this.passwordInput.fill(pass);
    await this.signInButton.click();
  }
}

// ── Pattern 3: Constructor-assigned locators ───────────────────
export class SearchPage {
  searchBox: Locator;
  searchButton: Locator;
  resultsList: Locator;

  constructor(page: Page) {
    this.searchBox = page.getByPlaceholder('Search...');
    this.searchButton = page.getByRole('button', { name: 'Search' });
    this.resultsList = page.locator('.results-list');
  }

  async search(query: string) {
    await this.searchBox.fill(query);
    await this.searchButton.click();
  }
}

// ── Pattern 4: Wrapped locator helpers ─────────────────────────
export class FormPage {
  constructor(private page: Page) {}

  getInput(name: string) {
    return this.page.getByTestId(name);
  }

  getButton(label: string) {
    return this.page.getByRole('button', { name: label });
  }

  async fillField(name: string, value: string) {
    await this.getInput(name).fill(value);
  }

  async clickAction(label: string) {
    await this.getButton(label).click();
  }
}

// ── Pattern 5: Nested internal method chains ───────────────────
export class RegistrationPage {
  constructor(private page: Page) {}

  get firstNameInput() {
    return this.page.getByTestId('first-name');
  }

  get lastNameInput() {
    return this.page.getByTestId('last-name');
  }

  get emailInput() {
    return this.page.getByTestId('reg-email');
  }

  get passwordInput() {
    return this.page.getByTestId('reg-password');
  }

  get submitButton() {
    return this.page.getByRole('button', { name: 'Register' });
  }

  async fillName(first: string, last: string) {
    await this.firstNameInput.fill(first);
    await this.lastNameInput.fill(last);
  }

  async fillCredentials(email: string, password: string) {
    await this.emailInput.fill(email);
    await this.passwordInput.fill(password);
  }

  async submitForm() {
    await this.submitButton.click();
  }

  async register(first: string, last: string, email: string, password: string) {
    await this.fillName(first, last);
    await this.fillCredentials(email, password);
    await this.submitForm();
  }
}
