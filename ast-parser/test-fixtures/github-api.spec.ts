import { test, expect } from '@playwright/test';

const API_BASE = 'https://api.github.com';
const REPO = 'test-repo';

test.use({
  baseURL: 'https://api.github.com',
  extraHTTPHeaders: {
    'Authorization': `Bearer ${process.env.GITHUB_TOKEN}`,
    'Accept': 'application/vnd.github.v3+json',
  },
});

test.beforeEach(async ({ request }) => {
  const health = await request.get('/');
  expect(health.status()).toBe(200);
});

test.describe('GitHub Issues API', () => {
  test.beforeEach(async ({ request }) => {
    const auth = await request.get('/user');
    expect(auth.status()).toBe(200);
  });

  test('should create an issue', async ({ request }) => {
    const uniqueTitle = `Bug report ${Date.now()}`;
    const resp = await request.post(`/repos/${REPO}/issues`, {
      data: {
        title: uniqueTitle,
        body: 'This is a test issue',
        labels: ['bug'],
      },
      headers: {
        'Content-Type': 'application/json',
      },
    });
    expect(resp.status()).toBe(201);
    const json = await resp.json();
    expect(json.title).toBe(uniqueTitle);
  });

  test('should list issues', async ({ request }) => {
    const resp = await request.get(`/repos/${REPO}/issues`);
    expect(resp.status()).toBe(200);
  });
});

test('standalone health check', async ({ request }) => {
  const start = Date.now();
  const resp = await request.get('/');
  expect(resp.ok()).toBeTruthy();
});
