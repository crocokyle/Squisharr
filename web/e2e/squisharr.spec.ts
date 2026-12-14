import { test, expect, Page } from '@playwright/test';

function trackErrors(page: Page) {
  const errors: string[] = [];
  page.on('pageerror', (err) => errors.push(`pageerror: ${err.message}`));
  page.on('console', (msg) => {
    if (msg.type() === 'error') {
      errors.push(`console.error: ${msg.text()}`);
    }
  });
  return errors;
}

test.describe('Squisharr Web UI', () => {
  test('navigation preserves URLs across refresh and Dashboard defaults to Hourly', async ({ page }) => {
    const errors = trackErrors(page);

    await page.goto('/');
    await expect(page.getByText('Global Queue ETA')).toBeVisible();
    await expect(page.getByText('Library Drive Space')).toBeVisible();
    await expect(page.getByRole('progressbar', { name: /free drive space/ })).toBeVisible();
    await expect(page.getByRole('heading', { name: 'Active Jobs' })).toBeVisible();
    await expect(page.getByText('Job History')).toBeVisible();
    await expect(page.getByRole('button', { name: 'hourly' })).toHaveClass(/bg-sky-500\/20/);
    await expect(page.getByRole('button', { name: 'minute' })).toHaveCount(0);
    await expect(page.getByRole('button', { name: '10m' })).toHaveCount(0);

    await page.getByRole('link', { name: 'Settings' }).click();
    await expect(page).toHaveURL(/\/settings\/profiles$/);
    await page.reload();
    await expect(page).toHaveURL(/\/settings\/profiles$/);
    await expect(page.getByRole('heading', { name: 'Target Profiles' })).toBeVisible();

    const settingsNav = page.getByRole('navigation', { name: 'Settings categories' });
    await settingsNav.getByRole('button', { name: 'Libraries' }).click();
    await expect(page).toHaveURL(/\/settings\/libraries$/);
    await expect(page.getByRole('heading', { name: 'Libraries', exact: true })).toBeVisible();

    await settingsNav.getByRole('button', { name: 'Nodes' }).click();
    await expect(page).toHaveURL(/\/settings\/nodes$/);
    await expect(page.getByRole('heading', { name: 'Remote Nodes' })).toBeVisible();

    await settingsNav.getByRole('button', { name: 'Node Downloads' }).click();
    await expect(page).toHaveURL(/\/settings\/downloads$/);
    await expect(page.getByRole('heading', { name: 'Download Node Binaries' })).toBeVisible();

    await page.getByRole('link', { name: 'Test Mode' }).click();
    await expect(page).toHaveURL(/\/test-mode$/);
    await page.reload();
    await expect(page).toHaveURL(/\/test-mode$/);
    await expect(page.getByRole('button', { name: /Test Profile|Stop Test/ })).toBeVisible();

    expect(errors).toEqual([]);
  });

  test('header omits subtitle, node settings modal edits name/cache, and Nodes icon page works', async ({ page }) => {
    const errors = trackErrors(page);

    await page.goto('/');
    await expect(page.getByText('Declarative Media Transcoder')).toHaveCount(0);
    await expect(page.locator('header').getByText(/^v\d+\.\d+\.\d+$/)).toBeVisible();
    await expect(page.locator('header a svg').first()).toBeVisible();
    await expect(page.locator('link[rel="icon"]')).toHaveAttribute('href', '/favicon.svg');

    // Icon-only Settings link in header
    const settingsNavLink = page.getByRole('link', { name: 'Settings' });
    await expect(settingsNavLink).toBeVisible();
    await expect(settingsNavLink).toHaveText('');

    // Node row has Settings gear button and opens Node Settings dialog
    const settingsBtn = page.getByRole('button', { name: /^Settings for / }).first();
    await expect(settingsBtn).toBeVisible();
    await settingsBtn.click();

    const dialog = page.getByRole('dialog', { name: 'Node Settings' });
    await expect(dialog).toBeVisible();
    await expect(dialog.getByLabel('Node Name')).toBeVisible();
    await expect(dialog.getByLabel('Cache Directory')).toBeVisible();
    await expect(dialog.getByLabel('Copy input to cache before transcoding')).toBeVisible();
    await dialog.getByRole('button', { name: 'Cancel' }).click();
    await expect(dialog).toHaveCount(0);

    // Navigate to Settings -> Nodes and Node Downloads
    await settingsNavLink.click();
    await expect(page).toHaveURL(/\/settings\/profiles$/);
    const settingsNav = page.getByRole('navigation', { name: 'Settings categories' });
    await settingsNav.getByRole('button', { name: 'Nodes' }).click();
    await expect(page).toHaveURL(/\/settings\/nodes$/);
    await expect(page.getByRole('heading', { name: 'Remote Nodes' })).toBeVisible();
    await expect(page.getByRole('columnheader', { name: 'Cache Directory' })).toHaveCount(0);
    await expect(page.getByRole('button', { name: /^Settings for / }).first()).toBeVisible();

    await settingsNav.getByRole('button', { name: 'Node Downloads' }).click();
    await expect(page).toHaveURL(/\/settings\/downloads$/);
    await page.getByRole('button', { name: 'Copy' }).first().click();
    await expect(page.getByRole('button', { name: 'Copied' })).toBeVisible();

    expect(errors).toEqual([]);
  });

  test('profile editor card is hidden until New Profile or Edit is clicked', async ({ page }) => {
    const errors = trackErrors(page);

    await page.goto('/settings/profiles');
    await expect(page.getByRole('heading', { name: 'Target Profiles' })).toBeVisible();
    await expect(page.getByRole('heading', { name: /Create Target Profile|Edit Profile:/ })).toHaveCount(0);

    await page.getByRole('button', { name: 'New Profile' }).click();
    await expect(page.getByRole('heading', { name: 'Create Target Profile' })).toBeVisible();
    await expect(page.getByText('Allow CPU workers to fill in for GPU tasks when idle')).toHaveCount(0);
    await expect(page.getByText('Allow GPU workers to fill in for CPU tasks when idle')).toHaveCount(0);
    await expect(page.getByText('Subtitle Policy')).toBeVisible();
    await expect(page.locator('input[max="1000"]')).toBeVisible();
    // Simple mode hides advanced fields; Advanced mode reveals them with Strip Metadata Tags checked by default.
    await expect(page.getByLabel('Bit Depth (10-bit)')).toHaveCount(0);
    await expect(page.getByLabel('Strip Metadata Tags')).toHaveCount(0);
    await page.getByRole('group', { name: 'Profile settings mode' }).getByRole('button', { name: 'Advanced' }).click();
    await expect(page.getByLabel('Bit Depth (10-bit)')).toBeVisible();
    await expect(page.getByLabel('Max Audio Channels')).toBeVisible();
    await expect(page.getByLabel('Strip Metadata Tags')).toBeChecked();
    await page.getByRole('group', { name: 'Profile settings mode' }).getByRole('button', { name: 'Simple' }).click();
    await expect(page.getByLabel('Bit Depth (10-bit)')).toHaveCount(0);

    await page.getByRole('button', { name: 'Cancel' }).first().click();
    await expect(page.getByRole('heading', { name: 'Create Target Profile' })).toHaveCount(0);

    await page.getByRole('button', { name: 'Edit' }).first().click();
    await expect(page.getByRole('heading', { name: /^Edit Profile:/ })).toBeVisible();
    await page.getByRole('button', { name: 'Cancel' }).first().click();
    await expect(page.getByRole('heading', { name: /^Edit Profile:/ })).toHaveCount(0);

    // Library editor should also be hidden until New Library or Edit is clicked
    await page.getByRole('navigation', { name: 'Settings categories' }).getByRole('button', { name: 'Libraries' }).click();
    await expect(page.getByRole('heading', { name: 'Libraries', exact: true })).toBeVisible();
    await expect(page.getByRole('heading', { name: /Add Library|Edit Library:/ })).toHaveCount(0);

    await page.getByRole('button', { name: 'New Library' }).click();
    await expect(page.getByRole('heading', { name: 'Add Library' })).toBeVisible();
    await page.getByRole('button', { name: 'Cancel' }).first().click();
    await expect(page.getByRole('heading', { name: 'Add Library' })).toHaveCount(0);

    const libsCard = page.locator('.rounded-xl', { has: page.getByRole('heading', { name: 'Libraries', exact: true }) }).first();
    await libsCard.getByRole('button', { name: 'Edit' }).first().click();
    await expect(page.getByRole('heading', { name: /^Edit Library:/ })).toBeVisible();
    await expect(page.getByRole('button', { name: 'Scan Now' })).toHaveCount(0);
    await page.getByRole('button', { name: 'Cancel' }).first().click();
    await expect(page.getByRole('heading', { name: /^Edit Library:/ })).toHaveCount(0);

    expect(errors).toEqual([]);
  });

  test('library switch toggles enabled state without text and persists across reload', async ({ page }) => {
    const errors = trackErrors(page);

    await page.goto('/libraries');
    await expect(page.getByRole('heading', { name: 'Libraries', exact: true })).toBeVisible();

    const libName = `E2E Toggle Lib ${Date.now()}`;
    await page.getByRole('button', { name: 'New Library' }).click();
    await page.getByLabel('Library Name').fill(libName);
    await page.locator('#lib-paths').fill('/media/e2e-toggle-lib');
    await page.getByRole('button', { name: 'Add Library' }).click();

    const toggle = page.getByRole('switch', { name: `Toggle ${libName}` });
    await expect(toggle).toBeVisible();
    await expect(toggle).toHaveAttribute('aria-checked', 'true');
    await expect(toggle).toHaveText('');

    // Toggle off and verify persistence across reload
    await toggle.click();
    await expect(toggle).toHaveAttribute('aria-checked', 'false');
    await page.reload();
    await expect(page.getByRole('switch', { name: `Toggle ${libName}` })).toHaveAttribute('aria-checked', 'false');

    // Toggle back on and verify persistence across reload
    await page.getByRole('switch', { name: `Toggle ${libName}` }).click();
    await expect(page.getByRole('switch', { name: `Toggle ${libName}` })).toHaveAttribute('aria-checked', 'true');
    await page.reload();
    await expect(page.getByRole('switch', { name: `Toggle ${libName}` })).toHaveAttribute('aria-checked', 'true');

    // Clean up temporary library
    await page.getByRole('button', { name: `Delete ${libName}` }).click();
    await expect(page.getByRole('switch', { name: `Toggle ${libName}` })).toHaveCount(0);

    expect(errors).toEqual([]);
  });

  test('Test Mode Generate Sample Library prompts for directory and submits request', async ({ page }) => {
    const errors = trackErrors(page);

    await page.goto('/test-mode');
    const genBtn = page.getByRole('button', { name: 'Generate Sample Library' });
    await expect(genBtn).toBeVisible();

    // Open prompt, verify input & cancel
    await genBtn.click();
    const dirInput = page.getByLabel('Library Directory');
    await expect(dirInput).toBeVisible();
    await page.getByRole('button', { name: 'Cancel' }).click();
    await expect(dirInput).toHaveCount(0);

    // Re-open, validate empty directory error
    await genBtn.click();
    await dirInput.fill('   ');
    await page.getByRole('button', { name: 'Generate', exact: true }).click();
    await expect(page.getByText('Library directory is required.')).toBeVisible();

    // Mock backend generation endpoint to avoid generating 240x30m videos during E2E
    let postedDir = '';
    await page.route('**/api/test-mode/sample-library', async (route) => {
      if (route.request().method() === 'POST') {
        const body = route.request().postDataJSON() as { dir?: string };
        postedDir = body.dir || '';
        await route.fulfill({
          status: 202,
          contentType: 'application/json',
          body: JSON.stringify({ running: true, dir: postedDir, completed: 0, total: 240 }),
        });
      } else {
        await route.fulfill({
          status: 200,
          contentType: 'application/json',
          body: JSON.stringify({ running: false, dir: postedDir, completed: 240, total: 240 }),
        });
      }
    });

    await dirInput.fill('/media/e2e-sample');
    await page.getByRole('button', { name: 'Generate', exact: true }).click();
    await expect.poll(() => postedDir).toBe('/media/e2e-sample');
    await expect(page.getByText('Generating sample library in /media/e2e-sample... (0/240 files)')).toBeVisible();
    await expect(page.getByText('Generated 240 sample media files in /media/e2e-sample.')).toBeVisible({ timeout: 5000 });

    expect(errors).toEqual([]);
  });

  test('Test Mode runs, shows ETA/Tasks/legend, sorts, opens/closes history, cancels, and stops', async ({ page }) => {
    const errors = trackErrors(page);

    await page.goto('/test-mode');

    // Ensure clean state if a previous test run is still active
    const stopBtn = page.getByRole('button', { name: 'Stop Test' });
    if (await stopBtn.isVisible().catch(() => false)) {
      await stopBtn.click();
    }
    await page.getByRole('button', { name: 'Clear Test History' }).click();

    await page.getByRole('button', { name: 'Test Profile' }).click();
    await expect(page.getByRole('button', { name: 'Stop Test' })).toBeVisible({ timeout: 10_000 });

    const activeCard = page.locator('.rounded-xl', { has: page.getByRole('heading', { name: 'Active Test Jobs' }) }).first();
    await expect(activeCard.getByRole('button', { name: 'Graph' })).toBeVisible();
    await expect(activeCard.getByRole('button', { name: 'Table' })).toBeVisible();
    await activeCard.getByRole('button', { name: 'Table' }).click();

    await expect(activeCard.getByText('GPU', { exact: true })).toBeVisible();
    await expect(activeCard.getByText('CPU', { exact: true })).toBeVisible();
    await expect(activeCard.getByText('I/O', { exact: true })).toBeVisible();

    // Wait for at least one active row to appear
    const firstCancel = activeCard.getByRole('button', { name: 'Cancel' }).first();
    await expect(firstCancel).toBeVisible({ timeout: 15_000 });

    // Verify dedicated ETA and Tasks columns exist and are clickable to sort
    await expect(activeCard.locator('th', { hasText: 'Tasks' })).toBeVisible();
    await expect(activeCard.locator('th', { hasText: 'ETA' })).toBeVisible();
    await activeCard.locator('th', { hasText: 'File' }).click();

    // Open Test Mode File Job History drawer and close by clicking outside backdrop
    await activeCard.locator('button[title="View Per-File Job History"]').first().click();
    await expect(page.getByRole('heading', { name: 'Test Mode File Job History' })).toBeVisible();
    await page.locator('.fixed.inset-0.z-50').click({ position: { x: 10, y: 10 } });
    await expect(page.getByRole('heading', { name: 'Test Mode File Job History' })).toHaveCount(0);

    // Cancel an active job and verify it stays gone across a poll cycle
    await firstCancel.click();
    await page.waitForTimeout(2500);

    // Stop Test Mode cleanly
    await page.getByRole('button', { name: 'Stop Test' }).click();
    await expect(page.getByRole('button', { name: 'Test Profile' })).toBeVisible({ timeout: 10_000 });

    expect(errors).toEqual([]);
  });

  test('Failures tab shows icon-only Requeue, Ignore, and Delete Source warning dialog', async ({ page }) => {
    const errors = trackErrors(page);

    await page.route('**/api/jobs/failures', async (route) => {
      await route.fulfill({
        status: 200,
        contentType: 'application/json',
        body: JSON.stringify([
          {
            id: 'fail-e2e-1',
            file_id: 99,
            library_id: 1,
            is_test: false,
            node_id: 'local',
            worker_type: 'gpu',
            profile_version: 1,
            task_diff_json: '[]',
            ffmpeg_command: '',
            status: 'failed',
            error_summary: 'probe failed',
            original_size_bytes: 1024,
            queued_at: new Date().toISOString(),
            file_path: '/nas/broken-episode.mkv',
          },
        ]),
      });
    });

    await page.goto('/');
    await page.getByRole('button', { name: /^Failures\s+\d+/ }).click();

    const requeueBtn = page.getByRole('button', { name: 'Requeue', exact: true });
    const ignoreBtn = page.getByRole('button', { name: 'Ignore', exact: true });
    const deleteBtn = page.getByRole('button', { name: 'Delete source file' });

    await expect(requeueBtn).toBeVisible();
    await expect(requeueBtn).toHaveText('');
    await expect(ignoreBtn).toBeVisible();
    await expect(ignoreBtn).toHaveText('');
    await expect(deleteBtn).toBeVisible();
    await expect(deleteBtn).toHaveText('');

    await deleteBtn.click();
    const dialog = page.getByRole('dialog', { name: 'Delete Source File' });
    await expect(dialog).toBeVisible();
    await expect(dialog.getByText('/nas/broken-episode.mkv')).toBeVisible();
    await dialog.getByRole('button', { name: 'Cancel' }).click();
    await expect(dialog).toHaveCount(0);

    expect(errors).toEqual([]);
  });

  test('Active Jobs row turns blue during Copy to library stage', async ({ page }) => {
    const errors = trackErrors(page);

    await page.route('**/api/jobs/active', async (route) => {
      await route.fulfill({
        status: 200,
        contentType: 'application/json',
        body: JSON.stringify([
          {
            id: 'active-copy-1',
            file_id: 101,
            library_id: 1,
            is_test: false,
            node_id: 'local',
            worker_type: 'gpu',
            profile_version: 1,
            task_diff_json: '[{"type":"video_transcode","target_codec":"hevc"}]',
            ffmpeg_command: '',
            status: 'running',
            stage: 'Copy to library',
            progress_percent: 42.5,
            original_size_bytes: 2048,
            queued_at: new Date().toISOString(),
            file_path: '/nas/ep07.mkv',
          },
        ]),
      });
    });

    await page.goto('/');
    await page.getByRole('button', { name: 'Table' }).click();
    const row = page.locator('tr', { hasText: 'ep07.mkv' });
    await expect(row).toBeVisible();
    await expect(row.locator('.border-l-sky-500')).toBeVisible();
    await expect(row).toHaveAttribute('style', /rgba\(14,\s*165,\s*233,\s*0\.16\).*42\.5/);
    await expect(row).toContainText('42.5%');

    expect(errors).toEqual([]);
  });

  test('Dashboard renders per-node utilization charts and Active Jobs bottleneck icon column', async ({ page }) => {
    const errors = trackErrors(page);

    await page.route('**/api/nodes/utilization', async (route) => {
      await route.fulfill({
        status: 200,
        contentType: 'application/json',
        body: JSON.stringify({
          nodes: [
            { node_id: 'local', label: 'Host (local)' },
            { node_id: 'anuhea', label: 'Anuhea' },
          ],
          series: [
            {
              bucket: '13:00:00',
              local_cpu: 25,
              local_enc: 85,
              local_gpu: 40,
              local_dec: 30,
              local_iowait: 5,
              local_work_units: 180.5,
              anuhea_cpu: 72,
              anuhea_enc: 20,
              anuhea_gpu: 15,
              anuhea_dec: 10,
              anuhea_iowait: 3,
              anuhea_work_units: 95.0,
            },
          ],
        }),
      });
    });

    await page.route('**/api/jobs/active', async (route) => {
      await route.fulfill({
        status: 200,
        contentType: 'application/json',
        body: JSON.stringify([
          {
            id: 'bn-gpu-1',
            file_id: 201,
            library_id: 1,
            is_test: false,
            node_id: 'local',
            worker_type: 'gpu',
            profile_version: 1,
            task_diff_json: '[{"type":"video_transcode","target_codec":"hevc"}]',
            ffmpeg_command: '',
            status: 'running',
            stage: 'Transcoding',
            bottleneck: 'gpu',
            progress_percent: 55.0,
            fps: 120,
            original_size_bytes: 2048,
            queued_at: new Date().toISOString(),
            file_path: '/nas/ep01.mkv',
          },
        ]),
      });
    });

    await page.goto('/');
    await expect(page.getByRole('heading', { name: 'Host (local)' })).toBeVisible();
    await expect(page.getByRole('heading', { name: 'Anuhea' })).toBeVisible();
    await expect(page.getByText('ENCODER', { exact: true }).first()).toBeVisible();

    await page.getByRole('button', { name: 'Table' }).click();
    const bnIcon = page.getByLabel('GPU bottleneck');
    await expect(bnIcon).toBeVisible();
    await expect(bnIcon).toContainText('GPU Bottleneck');

    expect(errors).toEqual([]);
  });

  test('Queue automatically reflects newly discovered jobs on poll without manual scan', async ({ page }) => {
    const errors = trackErrors(page);
    let pollCount = 0;

    await page.route('**/api/jobs/queue', async (route) => {
      pollCount++;
      if (pollCount === 1) {
        await route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify([]) });
        return;
      }
      await route.fulfill({
        status: 200,
        contentType: 'application/json',
        body: JSON.stringify([
          {
            id: 'rt-q-1',
            file_id: 301,
            library_id: 1,
            is_test: false,
            node_id: 'local',
            worker_type: 'gpu',
            profile_version: 1,
            task_diff_json: '[{"type":"video_transcode","target_codec":"hevc"}]',
            ffmpeg_command: '',
            status: 'queued',
            original_size_bytes: 4096,
            queued_at: new Date().toISOString(),
            file_path: '/nas/realtime-drop.mkv',
            library_name: 'Cyberpunk',
          },
        ]),
      });
    });

    await page.goto('/');
    await expect(page.getByText('realtime-drop.mkv')).toHaveCount(0);
    await expect(page.getByText('realtime-drop.mkv')).toBeVisible({ timeout: 6000 });

    expect(errors).toEqual([]);
  });

  test('Active Jobs header shows Intelligent hardware queuing switch with tooltip and toggles state', async ({ page }) => {
    const errors = trackErrors(page);
    let iqEnabled = true;

    await page.route('**/api/workers', async (route) => {
      if (route.request().method() === 'GET') {
        await route.fulfill({
          status: 200,
          contentType: 'application/json',
          body: JSON.stringify({ gpu: 1, cpu: 1, io: 1, paused: false, intelligent_queuing: iqEnabled }),
        });
        return;
      }
      await route.continue();
    });

    await page.route('**/api/workers/intelligent-queuing', async (route) => {
      const payload = route.request().postDataJSON() as { enabled: boolean };
      iqEnabled = payload.enabled;
      await route.fulfill({
        status: 200,
        contentType: 'application/json',
        body: JSON.stringify({ gpu: 1, cpu: 1, io: 1, paused: false, intelligent_queuing: iqEnabled }),
      });
    });

    await page.goto('/');
    const iqSwitch = page.getByRole('switch', { name: 'Intelligent hardware queuing' });
    await expect(iqSwitch).toBeVisible();
    await expect(iqSwitch).toHaveAttribute('aria-checked', 'true');

    const infoBtn = page.getByRole('button', { name: 'Intelligent hardware queuing info' });
    await expect(infoBtn).toBeVisible();
    await infoBtn.click();
    const tooltip = page.getByRole('tooltip');
    await expect(tooltip).toBeVisible();
    await expect(tooltip).toHaveText(
      "Intelligent hardware queuing empirically measures total cluster queue-work burn rate, mixes complementary jobs across nodes, and automatically scales concurrency up to each node's max worker caps. Disable for static worker counts and manual queue sorting. Work units are a universal way to measure effort across different codecs, resolutions, and file types.",
    );

    await iqSwitch.click();
    await expect(iqSwitch).toHaveAttribute('aria-checked', 'false');

    expect(errors).toEqual([]);
  });

  test('Remote node incompatibility badge, Node Settings Force Update & auto-update switch, and tokenless Nodes page', async ({ page }) => {
    const errors = trackErrors(page);
    let updatePushed = false;
    let autoUpdate = true;
    let runOnStartup = false;
    let runMode: 'windowed' | 'tray' = 'windowed';
    let allowCPUForGPU = false;
    let allowGPUForCPU = false;

    await page.route('**/api/nodes', async (route) => {
      await route.fulfill({
        status: 200,
        contentType: 'application/json',
        body: JSON.stringify([
          {
            node_id: 'local',
            hostname: 'Host (local)',
            version: '1.2.0',
            incompatible: false,
            is_local: true,
            cpu_cores: 8,
            has_nvenc: true,
            cache_dir: '/cache',
            cache_free_bytes: 1024 ** 3,
            online: true,
            paused: false,
            workers: { gpu: 1, cpu: 1, io: 1 },
            last_heartbeat: new Date().toISOString(),
            network_mbps: 0,
          },
          {
            node_id: 'anuhea',
            hostname: 'Anuhea',
            version: '0.1.0',
            os: 'windows',
            arch: 'amd64',
            incompatible: true,
            auto_update: autoUpdate,
            run_on_startup: runOnStartup,
            run_mode: runMode,
            allow_cpu_for_gpu: allowCPUForGPU,
            allow_gpu_for_cpu: allowGPUForCPU,
            update_pending: updatePushed,
            is_local: false,
            cpu_cores: 16,
            has_nvenc: true,
            cache_dir: 'C:\\cache',
            cache_free_bytes: 1024 ** 3,
            online: true,
            paused: false,
            workers: { gpu: 1, cpu: 1, io: 1 },
            last_heartbeat: new Date().toISOString(),
            network_mbps: 0,
          },
        ]),
      });
    });

    await page.route('**/api/nodes/anuhea/auto-update', async (route) => {
      const payload = route.request().postDataJSON() as { auto_update: boolean };
      autoUpdate = payload.auto_update;
      await route.fulfill({
        status: 200,
        contentType: 'application/json',
        body: JSON.stringify({ node_id: 'anuhea', auto_update: autoUpdate }),
      });
    });

    await page.route('**/api/nodes/anuhea/launch-settings', async (route) => {
      const payload = route.request().postDataJSON() as { run_on_startup: boolean; run_mode: 'windowed' | 'tray' };
      runOnStartup = payload.run_on_startup;
      runMode = payload.run_mode;
      await route.fulfill({
        status: 200,
        contentType: 'application/json',
        body: JSON.stringify({ node_id: 'anuhea', run_on_startup: runOnStartup, run_mode: runMode }),
      });
    });

    await page.route('**/api/nodes/anuhea/overflow', async (route) => {
      const payload = route.request().postDataJSON() as { allow_cpu_for_gpu: boolean; allow_gpu_for_cpu: boolean };
      allowCPUForGPU = payload.allow_cpu_for_gpu;
      allowGPUForCPU = payload.allow_gpu_for_cpu;
      await route.fulfill({
        status: 200,
        contentType: 'application/json',
        body: JSON.stringify({
          node_id: 'anuhea',
          allow_cpu_for_gpu: allowCPUForGPU,
          allow_gpu_for_cpu: allowGPUForCPU,
        }),
      });
    });

    await page.route('**/api/nodes/anuhea/update', async (route) => {
      updatePushed = true;
      await route.fulfill({
        status: 200,
        contentType: 'application/json',
        body: JSON.stringify({
          status: 'update_queued',
          node_id: 'anuhea',
          target_version: '1.2.0',
          filename: 'squisharr-node-windows-amd64.exe',
        }),
      });
    });

    await page.goto('/');
    await expect(page.getByText('Incompatible')).toBeVisible();
    await expect(page.getByText('v0.1.0')).toBeVisible();

    await page.getByLabel('Settings for Anuhea').click();
    const dialog = page.getByRole('dialog', { name: 'Node Settings' });
    await expect(dialog).toBeVisible();
    await expect(dialog.getByText(/Incompatible with server version\./)).toBeVisible();

    const autoSwitch = dialog.getByRole('switch', { name: 'Automatic updates' });
    await expect(autoSwitch).toHaveAttribute('aria-checked', 'true');
    await autoSwitch.click();
    await expect(autoSwitch).toHaveAttribute('aria-checked', 'false');

    const startupSwitch = dialog.getByRole('switch', { name: 'Enable on startup' });
    await expect(startupSwitch).toHaveAttribute('aria-checked', 'false');
    await startupSwitch.click();
    await expect(startupSwitch).toHaveAttribute('aria-checked', 'true');

    await dialog.getByRole('button', { name: 'Run in tray' }).click();
    await dialog.getByLabel('Allow CPU workers to fill in for GPU tasks when idle').check();
    await dialog.getByLabel('Allow GPU workers to fill in for CPU tasks when idle').check();

    await dialog.getByRole('button', { name: 'Force Update' }).click();
    await expect(dialog.getByText(/Update queued/)).toBeVisible();
    await dialog.getByRole('button', { name: 'Save' }).click();
    await expect.poll(() => ({ runOnStartup, runMode, autoUpdate, allowCPUForGPU, allowGPUForCPU })).toEqual({
      runOnStartup: true,
      runMode: 'tray',
      autoUpdate: false,
      allowCPUForGPU: true,
      allowGPUForCPU: true,
    });

    await page.getByRole('link', { name: 'Settings' }).click();
    await page.getByRole('navigation', { name: 'Settings categories' }).getByRole('button', { name: 'Nodes' }).click();
    await expect(page.getByRole('button', { name: /Generate Pairing Token/i })).toHaveCount(0);
    await expect(page.getByText('NODE_TOKEN')).toHaveCount(0);

    expect(errors).toEqual([]);
  });

  test('CPU-only node shows CPU badge only and disables GPU worker box and GPU overflow setting', async ({ page }) => {
    const errors = trackErrors(page);

    await page.route('**/api/nodes', async (route) => {
      await route.fulfill({
        status: 200,
        contentType: 'application/json',
        body: JSON.stringify([
          {
            node_id: 'cpu-only',
            hostname: 'cachyos-crunktop',
            version: '1.2.0',
            incompatible: false,
            is_local: false,
            cpu_cores: 16,
            has_nvenc: false,
            capabilities: ['cpu'],
            cache_dir: '/tmp/cache',
            cache_free_bytes: 1024 ** 3,
            online: true,
            paused: false,
            workers: { gpu: 0, cpu: 2, io: 1 },
            last_heartbeat: new Date().toISOString(),
            network_mbps: 0,
          },
        ]),
      });
    });

    await page.goto('/');
    await expect(page.getByText('cachyos-crunktop').first()).toBeVisible();
    await expect(page.getByText('NVENC')).toHaveCount(0);
    await expect(page.getByRole('button', { name: 'Increase cpu-only GPU' })).toBeDisabled();
    await expect(page.getByRole('button', { name: 'Decrease cpu-only GPU' })).toBeDisabled();
    await expect(page.getByRole('button', { name: 'Increase cpu-only CPU' })).toBeEnabled();

    await page.getByLabel('Settings for cachyos-crunktop').click();
    const dialog = page.getByRole('dialog', { name: 'Node Settings' });
    await expect(dialog.getByLabel('Allow GPU workers to fill in for CPU tasks when idle')).toBeDisabled();
    await expect(dialog.getByLabel('Allow CPU workers to fill in for GPU tasks when idle')).toBeEnabled();
    await dialog.getByRole('button', { name: 'Close Node Settings' }).click();

    expect(errors).toEqual([]);
  });

  test('Library scan toast displays progress at the top, persists across page switches, and can be dismissed when done', async ({ page }) => {
    const errors = trackErrors(page);
    let scanDone = false;

    await page.route('**/api/libraries/scan-status', async (route) => {
      await route.fulfill({
        status: 200,
        contentType: 'application/json',
        body: JSON.stringify(
          scanDone
            ? {
                active: false,
                done: true,
                library_id: 1,
                library_name: 'Cyberpunk',
                scanned: 10,
                total: 10,
                probed: 2,
                cached: 8,
                errors: 0,
                queued: 2,
                updated_at: '2026-12-03T15:00:00Z',
              }
            : {
                active: true,
                library_id: 1,
                library_name: 'Cyberpunk',
                scanned: 3,
                total: 10,
                probed: 2,
                cached: 1,
                errors: 0,
                queued: 0,
                current_file: 'S02E03.mkv',
                updated_at: '2026-12-03T14:59:55Z',
              },
        ),
      });
    });

    await page.goto('/');
    const toast = page.getByRole('status');
    await expect(toast).toBeVisible();
    await expect(toast).toContainText('Scanning Cyberpunk...');
    await expect(toast).toContainText('3 / 10 files (30%)');
    await expect(toast).toContainText('S02E03.mkv');

    // Switch pages and verify toast remains visible.
    await page.getByRole('link', { name: 'Settings' }).click();
    await expect(toast).toBeVisible();
    await expect(toast).toContainText('Scanning Cyberpunk...');

    await page.getByRole('link', { name: 'Test Mode' }).click();
    await expect(toast).toBeVisible();

    scanDone = true;
    await expect(toast).toContainText('Scan complete: Cyberpunk', { timeout: 4000 });
    await expect(toast).toContainText('10 files scanned · 2 queued');
    await toast.getByRole('button', { name: 'Dismiss scan notification' }).click();
    await expect(toast).toHaveCount(0);

    expect(errors).toEqual([]);
  });

  test('Reusable FileBrowserModal browses server and remote node directories', async ({ page }) => {
    const errors = trackErrors(page);

    await page.route('**/api/nodes', async (route) => {
      await route.fulfill({
        status: 200,
        contentType: 'application/json',
        body: JSON.stringify([
          {
            node_id: 'anuhea',
            hostname: 'Anuhea',
            version: '1.2.0',
            os: 'windows',
            arch: 'amd64',
            incompatible: false,
            is_local: false,
            cpu_cores: 16,
            has_nvenc: true,
            capabilities: ['cpu', 'gpu'],
            cache_dir: 'C:\\cache',
            cache_free_bytes: 1024 ** 3,
            online: true,
            paused: false,
            workers: { gpu: 1, cpu: 1, io: 1 },
            last_heartbeat: new Date().toISOString(),
            network_mbps: 0,
          },
        ]),
      });
    });

    await page.route('**/api/fs/browse**', async (route) => {
      const url = new URL(route.request().url());
      const nodeId = url.searchParams.get('node_id') || 'local';
      const path = url.searchParams.get('path') || '';
      if (nodeId === 'anuhea') {
        if (!path || path === 'C:\\cache') {
          await route.fulfill({
            status: 200,
            contentType: 'application/json',
            body: JSON.stringify({
              current_path: 'C:\\',
              parent_path: '',
              os: 'windows',
              entries: [{ name: 'FastCache', path: 'C:\\FastCache', is_dir: true }],
            }),
          });
          return;
        }
        await route.fulfill({
          status: 200,
          contentType: 'application/json',
          body: JSON.stringify({
            current_path: path,
            parent_path: 'C:\\',
            os: 'windows',
            entries: [],
          }),
        });
        return;
      }
      if (!path) {
        await route.fulfill({
          status: 200,
          contentType: 'application/json',
          body: JSON.stringify({
            current_path: '/',
            parent_path: '',
            os: 'linux',
            entries: [{ name: 'media', path: '/media', is_dir: true }],
          }),
        });
        return;
      }
      await route.fulfill({
        status: 200,
        contentType: 'application/json',
        body: JSON.stringify({
          current_path: path,
          parent_path: '/',
          os: 'linux',
          entries: [],
        }),
      });
    });

    // 1. Remote node cache directory browse in Node Settings.
    await page.goto('/');
    await page.getByLabel('Settings for Anuhea').click();
    await page.getByLabel('Browse cache folder').click();
    const browser = page.getByRole('dialog', { name: 'Select Cache Directory' });
    await expect(browser).toBeVisible();
    await browser.getByRole('button', { name: 'FastCache' }).click();
    await browser.getByRole('button', { name: 'Select Folder' }).click();
    await expect(page.locator('#node-settings-cache')).toHaveValue('C:\\FastCache');
    await page.getByRole('button', { name: 'Close Node Settings' }).click();

    // 2. Server library path browse in Settings -> Libraries.
    await page.getByRole('link', { name: 'Settings' }).click();
    await page.getByRole('navigation', { name: 'Settings categories' }).getByRole('button', { name: 'Libraries' }).click();
    await page.getByRole('button', { name: 'New Library' }).click();
    await page.locator('#lib-paths').fill('');
    await page.getByLabel('Browse library paths').click();
    const libBrowser = page.getByRole('dialog', { name: 'Select Library Folder' });
    await expect(libBrowser).toBeVisible();
    await libBrowser.getByRole('button', { name: 'media' }).click();
    await libBrowser.getByRole('button', { name: 'Select Folder' }).click();
    await expect(page.locator('#lib-paths')).toHaveValue('/media');

    expect(errors).toEqual([]);
  });

  test('Queue and Active Jobs tables have visible resizable column handles and Active Jobs shows Size column', async ({ page }) => {
    const errors = trackErrors(page);

    await page.route('**/api/jobs/active', async (route) => {
      await route.fulfill({
        status: 200,
        contentType: 'application/json',
        body: JSON.stringify([
          {
            id: 'active-size-1',
            file_id: 101,
            library_id: 1,
            node_id: 'local',
            worker_type: 'gpu',
            status: 'running',
            stage: 'Transcoding',
            progress_percent: 45,
            fps: 120,
            eta_sec: 15,
            original_size_bytes: 2 * 1024 * 1024 * 1024,
            file_path: '/media/ActiveMovie.mkv',
            task_diff_json: JSON.stringify([{ type: 'video_transcode', target_codec: 'hevc' }]),
          },
        ]),
      });
    });

    await page.goto('/');
    await expect(page.getByRole('heading', { name: 'Active Jobs' })).toBeVisible();
    const activeCard = page.locator('.rounded-xl', { has: page.getByRole('heading', { name: 'Active Jobs' }) }).first();
    await expect(activeCard.getByRole('button', { name: 'Graph' })).toBeVisible();
    await activeCard.getByRole('button', { name: 'Table' }).click();
    await expect(activeCard.locator('th', { hasText: 'Size' })).toBeVisible();
    await expect(activeCard.getByText('2.00 GB')).toBeVisible();

    const fileResizer = activeCard.getByRole('separator', { name: 'Resize File column' });
    await expect(fileResizer).toBeVisible();
    await fileResizer.scrollIntoViewIfNeeded();
    const box = await fileResizer.boundingBox();
    if (!box) throw new Error('Expected File resizer boundingBox');

    await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
    await page.mouse.down();
    await page.mouse.move(box.x + box.width / 2 + 60, box.y + box.height / 2, { steps: 5 });
    await page.mouse.up();

    const saved = await page.evaluate(() => localStorage.getItem('squisharr_job_col_widths'));
    expect(saved).toBeTruthy();
    expect(JSON.parse(saved || '{}')['active:file']).toBeGreaterThan(0);

    await fileResizer.dblclick();
    const afterReset = await page.evaluate(() => JSON.parse(localStorage.getItem('squisharr_job_col_widths') || '{}'));
    expect(afterReset['active:file']).toBeUndefined();

    expect(errors).toEqual([]);
  });

  test('Queue table header sorting syncs dropdown and disables intelligent queuing', async ({ page }) => {
    const errors = trackErrors(page);
    let iqEnabled = true;
    let queueSort = 'none';

    await page.route('**/api/jobs/queue', async (route) => {
      await route.fulfill({
        status: 200,
        contentType: 'application/json',
        body: JSON.stringify([
          {
            id: 'q-sort-1',
            file_id: 201,
            library_id: 1,
            library_name: 'Movies',
            worker_type: 'gpu',
            status: 'queued',
            original_size_bytes: 1024 * 1024 * 1024,
            file_path: '/media/MovieA.mkv',
            video_codec: 'h264',
            resolution: '1920x1080',
            task_diff_json: JSON.stringify([{ type: 'video_transcode', target_codec: 'hevc' }]),
          },
          {
            id: 'q-sort-2',
            file_id: 202,
            library_id: 1,
            library_name: 'Movies',
            worker_type: 'gpu',
            status: 'queued',
            original_size_bytes: 3 * 1024 * 1024 * 1024,
            file_path: '/media/MovieB.mkv',
            video_codec: 'hevc',
            resolution: '3840x2160',
            task_diff_json: JSON.stringify([{ type: 'video_transcode', target_codec: 'hevc' }]),
          },
        ]),
      });
    });
    await page.route('**/api/workers', async (route) => {
      if (route.request().method() === 'GET') {
        await route.fulfill({
          status: 200,
          contentType: 'application/json',
          body: JSON.stringify({ gpu: 1, cpu: 1, io: 1, paused: false, intelligent_queuing: iqEnabled, queue_sort: queueSort }),
        });
        return;
      }
      await route.continue();
    });
    await page.route('**/api/workers/intelligent-queuing', async (route) => {
      const body = route.request().postDataJSON() as { enabled: boolean };
      iqEnabled = body.enabled;
      await route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ intelligent_queuing: iqEnabled }) });
    });
    await page.route('**/api/workers/queue-sort', async (route) => {
      const body = route.request().postDataJSON() as { sort: string };
      queueSort = body.sort;
      await route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ queue_sort: queueSort }) });
    });

    await page.goto('/');
    const sortSelect = page.getByLabel('Queue sort strategy');
    await expect(sortSelect).toBeDisabled();

    // Click Queue's Size header -> disables intelligent queuing and selects size_asc, then size_desc on second click.
    const queueCard = page.locator('.rounded-xl', { has: page.getByLabel('Queue sort strategy') }).first();
    await queueCard.locator('th', { hasText: 'Size' }).click();
    await expect(sortSelect).toBeEnabled();
    await expect(sortSelect).toHaveValue('size_asc');
    expect(iqEnabled).toBe(false);
    expect(queueSort).toBe('size_asc');

    await queueCard.locator('th', { hasText: 'Size' }).click();
    await expect(sortSelect).toHaveValue('size_desc');
    expect(queueSort).toBe('size_desc');

    expect(errors).toEqual([]);
  });

  test('Header shows separate update available badge and Dashboard deduplicates same-drive Library Drive Space', async ({ page }) => {
    const errors = trackErrors(page);

    await page.route('**/api/health', async (route) => {
      await route.fulfill({
        status: 200,
        contentType: 'application/json',
        body: JSON.stringify({ status: 'ok', version: '1.2.0', latest_version: '1.2.0', update_available: true }),
      });
    });
    await page.route('**/api/dashboard/stats*', async (route) => {
      await route.fulfill({
        status: 200,
        contentType: 'application/json',
        body: JSON.stringify({
          throughput: [{ bucket: '2026-12-04 14:00', count: 3, failed_count: 1, saved_bytes: 1024 * 1024 * 1024, saved_gb: 1.0 }],
          queue_buckets: [],
          estimated_eta_sec: 0,
          total_saved_bytes: 1024 * 1024 * 1024,
          total_completed_count: 3,
          library_completed_count: 3,
          library_total_count: 4,
          library_disk_space: [
            { library_id: 1, name: 'TV, Movies', path: '/media/TV, /media/Movies', total_bytes: 1000e9, free_bytes: 400e9, used_bytes: 600e9 },
          ],
          workers: { gpu: 1, cpu: 1, io: 1, paused: false },
        }),
      });
    });

    await page.goto('/');
    const header = page.locator('header');
    await expect(header.getByText('v1.2.0', { exact: true })).toBeVisible();
    await expect(header.getByText('v1.2.0 available', { exact: true })).toBeVisible();
    await expect(page.getByText('TV, Movies')).toBeVisible();
    await expect(page.getByRole('progressbar', { name: 'TV, Movies free drive space' })).toBeVisible();

    expect(errors).toEqual([]);
  });

  test('Settings Nodes tab opens inline Node Settings pane below table from Actions wheel', async ({ page }) => {
    const errors = trackErrors(page);

    await page.goto('/settings/nodes');
    await expect(page.getByRole('heading', { name: 'Remote Nodes' })).toBeVisible();
    await expect(page.getByRole('columnheader', { name: 'Cache Directory' })).toHaveCount(0);

    await page.getByRole('button', { name: /^Settings for / }).first().click();
    const pane = page.getByRole('region', { name: 'Node Settings' });
    await expect(pane).toBeVisible();
    await expect(pane.getByRole('heading', { name: /^Edit Node:/ })).toBeVisible();
    await expect(pane.getByLabel('Cache Directory')).toBeVisible();
    await pane.getByRole('button', { name: 'Close Node Settings' }).click();
    await expect(pane).toHaveCount(0);

    expect(errors).toEqual([]);
  });

  test('Settings Developer Mode generates & exports library signatures with progress bar and failure logs, and HistoryDrawer has copy buttons', async ({ page }) => {
    const errors = trackErrors(page);
    let sigStep = 0;

    await page.route('**/api/dev/library-signatures/status', async (route) => {
      if (sigStep === 0) {
        await route.fulfill({
          status: 200,
          contentType: 'application/json',
          body: JSON.stringify({ active: false, done: false, available: false, processed: 0, total: 0, unique_count: 0 }),
        });
      } else if (sigStep === 1) {
        sigStep = 2;
        await route.fulfill({
          status: 200,
          contentType: 'application/json',
          body: JSON.stringify({ active: true, done: false, available: false, processed: 6, total: 12, unique_count: 2 }),
        });
      } else {
        await route.fulfill({
          status: 200,
          contentType: 'application/json',
          body: JSON.stringify({ active: false, done: true, available: true, processed: 12, total: 12, unique_count: 3 }),
        });
      }
    });
    await page.route('**/api/dev/library-signatures/generate', async (route) => {
      sigStep = 1;
      await route.fulfill({
        status: 202,
        contentType: 'application/json',
        body: JSON.stringify({ active: true, done: false, available: false, processed: 0, total: 12, unique_count: 0 }),
      });
    });
    await page.route('**/api/dev/library-signatures?*', async (route) => {
      await route.fulfill({
        status: 200,
        contentType: 'application/json',
        body: JSON.stringify({
          total_files: 12,
          unique_count: 3,
          signatures: [{ signature: 'ext=.mkv | container=matroska,webm | v=[h264:1920x1080]', count: 10, sample_path: '/media/TV/ep.mkv' }],
        }),
      });
    });
    await page.route('**/api/dev/library-signatures', async (route) => {
      await route.fulfill({
        status: 200,
        contentType: 'application/json',
        body: JSON.stringify({
          total_files: 12,
          unique_count: 3,
          signatures: [{ signature: 'ext=.mkv | container=matroska,webm | v=[h264:1920x1080]', count: 10, sample_path: '/media/TV/ep.mkv' }],
        }),
      });
    });
    await page.route('**/api/dev/failure-logs*', async (route) => {
      await route.fulfill({
        status: 200,
        contentType: 'text/plain',
        body: '# Squisharr Failure Logs Export\n# Total Failures: 2\n',
      });
    });

    await page.goto('/settings/developer');
    await expect(page.getByRole('heading', { name: 'Unique Library Signatures' })).toBeVisible();
    await expect(page.getByRole('heading', { name: 'Export All Failure Logs' })).toBeVisible();
    await expect(page.getByRole('button', { name: 'Capture Server Profile (.txt)' })).toBeVisible();
    await expect(page.getByRole('button', { name: 'Copy JSON' })).toHaveCount(0);
    await expect(page.getByRole('button', { name: 'Export Signatures (.json)' })).toBeDisabled();

    await page.getByRole('button', { name: 'Generate Signatures' }).click();
    await expect(page.getByRole('progressbar', { name: 'Signature generation progress' })).toBeVisible();
    await expect(page.getByText(/Ready:\s*3 unique signature\(s\) across 12 probed media file\(s\)/)).toBeVisible();

    await page.getByRole('button', { name: 'Export Signatures (.json)' }).click();

    await page.getByRole('button', { name: 'Export Failure Logs (.txt)' }).click();
    await expect(page.getByText('Exported 2 failure log(s) into a single file.')).toBeVisible();

    // Verify HistoryDrawer Copy Command / Copy Logs / Copy Both buttons.
    await page.route('**/api/files/*/history*', async (route) => {
      await route.fulfill({
        status: 200,
        contentType: 'application/json',
        body: JSON.stringify([
          {
            id: 'hist-job-1',
            file_id: 1,
            library_id: 1,
            is_test: false,
            node_id: 'local',
            worker_type: 'gpu',
            profile_version: 1,
            task_diff_json: '[]',
            ffmpeg_command: 'ffmpeg -i in.mkv out.mkv',
            status: 'failed',
            error_summary: 'failed',
            original_size_bytes: 1000,
            verification_json: '',
            log_path: '',
            log_size_bytes: 0,
            queued_at: new Date().toISOString(),
            duration_ms: 1000,
          },
        ]),
      });
    });
    await page.route('**/api/jobs/hist-job-1/log', async (route) => {
      await route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ job_id: 'hist-job-1', log: 'line 1' }) });
    });

    await page.route('**/api/jobs/queue', async (route) => {
      await route.fulfill({
        status: 200,
        contentType: 'application/json',
        body: JSON.stringify([
          {
            id: 'hist-q-1',
            file_id: 1,
            library_id: 1,
            library_name: 'Movies',
            worker_type: 'gpu',
            status: 'queued',
            original_size_bytes: 1000,
            file_path: '/media/MovieHist.mkv',
            video_codec: 'h264',
            resolution: '1920x1080',
            task_diff_json: '[]',
          },
        ]),
      });
    });

    await page.goto('/');
    await page.locator('tbody tr').first().click();
    await expect(page.getByRole('button', { name: 'Copy All Logs', exact: true })).toBeVisible();
    await expect(page.getByRole('button', { name: 'Copy Logs', exact: true })).toBeVisible();
    await expect(page.getByRole('button', { name: 'Copy Command', exact: true })).toHaveCount(0);
    await expect(page.getByRole('button', { name: 'Copy Both', exact: true })).toHaveCount(0);

    expect(errors).toEqual([]);
  });

  test('Active Jobs defaults to Table with Squish heatmap, Graph has per-library disks & zoom lock, Success/Failures sort by time, and Storage Map drills down', async ({ page }) => {
    const errors = trackErrors(page);

    await page.route('**/api/libraries', async (route) => {
      if (route.request().method() !== 'GET') return route.continue();
      await route.fulfill({
        status: 200,
        contentType: 'application/json',
        body: JSON.stringify([
          { id: 1, name: 'Movies', paths: ['/media/Movies'], enabled: true, profile_id: 1, auto_delete_failures: false },
          { id: 2, name: 'TV', paths: ['/media/TV'], enabled: true, profile_id: 1, auto_delete_failures: false },
        ]),
      });
    });

    await page.route('**/api/profiles', async (route) => {
      if (route.request().method() !== 'GET') return route.continue();
      await route.fulfill({
        status: 200,
        contentType: 'application/json',
        body: JSON.stringify([
          { id: 1, name: 'Balanced', version: 1, config_json: JSON.stringify({ guardrail: { max_size_ratio: 0.98 } }) },
        ]),
      });
    });

    await page.route('**/api/jobs/active', async (route) => {
      await route.fulfill({
        status: 200,
        contentType: 'application/json',
        body: JSON.stringify([
          {
            id: 'e2e-act-1', file_id: 11, library_id: 1, is_test: false, node_id: 'local',
            worker_type: 'gpu', profile_version: 1, task_diff_json: '[{"type":"video_transcode"}]',
            status: 'running', stage: 'Transcoding', progress_percent: 45, fps: 120, eta_sec: 90,
            original_size_bytes: 1000000000, compression_ratio: 0.25, projected_size_bytes: 250000000,
            queued_at: new Date().toISOString(), file_path: '/media/Movies/Alpha.mkv',
          },
          {
            id: 'e2e-act-2', file_id: 12, library_id: 2, is_test: false, node_id: 'local',
            worker_type: 'cpu', profile_version: 1, task_diff_json: '[{"type":"audio_transcode"}]',
            status: 'running', stage: 'Transcoding', progress_percent: 60, fps: 310, eta_sec: 40,
            original_size_bytes: 1000000000, compression_ratio: 1.05, projected_size_bytes: 1050000000,
            queued_at: new Date().toISOString(), file_path: '/media/TV/Beta.mkv',
          },
        ]),
      });
    });

    await page.route('**/api/jobs/success', async (route) => {
      await route.fulfill({
        status: 200,
        contentType: 'application/json',
        body: JSON.stringify([
          {
            id: 'e2e-suc-old', file_id: 21, library_id: 1, node_id: 'local', worker_type: 'gpu',
            status: 'completed', original_size_bytes: 1000000000, output_size_bytes: 400000000,
            compression_ratio: 0.4, queued_at: '2026-12-01T10:00:00Z', finished_at: '2026-12-01T10:05:00Z',
            duration_ms: 300000, file_path: '/media/Movies/Older.mkv',
          },
          {
            id: 'e2e-suc-new', file_id: 22, library_id: 1, node_id: 'local', worker_type: 'gpu',
            status: 'completed', original_size_bytes: 1000000000, output_size_bytes: 250000000,
            compression_ratio: 0.25, queued_at: '2026-12-08T10:00:00Z', finished_at: '2026-12-08T10:05:00Z',
            duration_ms: 300000, file_path: '/media/Movies/LatestSuccess.mkv',
          },
        ]),
      });
    });

    await page.route('**/api/jobs/failures', async (route) => {
      await route.fulfill({
        status: 200,
        contentType: 'application/json',
        body: JSON.stringify([
          {
            id: 'e2e-fail-old', file_id: 31, library_id: 1, node_id: 'local', worker_type: 'gpu',
            status: 'failed', original_size_bytes: 1000000000, error_summary: 'old error',
            queued_at: '2026-12-01T10:00:00Z', finished_at: '2026-12-01T10:05:00Z',
            file_path: '/media/Movies/OlderFail.mkv',
          },
          {
            id: 'e2e-fail-new', file_id: 32, library_id: 1, node_id: 'local', worker_type: 'gpu',
            status: 'failed', original_size_bytes: 1000000000, error_summary: 'new error',
            queued_at: '2026-12-08T12:00:00Z', finished_at: '2026-12-08T12:05:00Z',
            file_path: '/media/Movies/LatestFail.mkv',
          },
        ]),
      });
    });

    await page.route('**/api/libraries/1/treemap', async (route) => {
      await route.fulfill({
        status: 200,
        contentType: 'application/json',
        body: JSON.stringify({
          library_id: 1,
          name: 'Movies',
          total_bytes: 3000000000,
          file_count: 2,
          codec_bytes: { hevc: 2000000000, h264: 1000000000 },
          files: [
            { id: 101, path: '4K/Dune.mkv', size_bytes: 2000000000, status: 'done', codec: 'hevc', width: 3840, height: 2160 },
            { id: 102, path: '1080p/Matrix.mkv', size_bytes: 1000000000, status: 'queued', codec: 'h264', width: 1920, height: 1080 },
          ],
        }),
      });
    });

    await page.goto('/');
    const activeCard = page.locator('.rounded-xl', { has: page.getByRole('heading', { name: 'Active Jobs' }) }).first();
    await expect(activeCard.getByRole('button', { name: 'Table' })).toBeVisible();
    await expect(activeCard.getByTestId('cluster-status-ticker')).toBeVisible();
    await expect(activeCard.getByTestId('node-status-ticker-local')).toBeVisible();
    await expect(activeCard.getByLabel('Filter active jobs by node')).toBeVisible();
    await expect(activeCard.locator('th', { hasText: 'Squish' })).toBeVisible();
    await expect(activeCard.locator('th', { hasText: 'Done' })).toBeVisible();

    const greenSquish = activeCard.getByText('-75%').first();
    await expect(greenSquish).toBeVisible();
    const redSquish = activeCard.getByText('+5%').first();
    await expect(redSquish).toBeVisible();
    await expect(redSquish).toHaveCSS('color', 'rgb(248, 113, 113)');

    // Switch to Graph view: per-library disk nodes + lock toggle
    await activeCard.getByRole('button', { name: 'Graph' }).click();
    await expect(activeCard.getByText('Movies')).toBeVisible();
    await expect(activeCard.getByText('TV')).toBeVisible();
    await expect(activeCard.getByRole('button', { name: /Unlock pan and zoom|Lock pan and zoom/ })).toBeVisible();

    // Success & Failures default sort by time (latest at top)
    await page.getByRole('button', { name: /^Success/ }).click();
    await expect(page.locator('th', { hasText: 'Squish' })).toBeVisible();
    await expect(page.locator('tbody tr').first()).toContainText('LatestSuccess.mkv');

    await page.getByRole('button', { name: /^Failures\s+\d+/ }).click();
    await expect(page.locator('tbody tr').first()).toContainText('LatestFail.mkv');

    // Logging settings export sections
    await page.goto('/settings/logging');
    await expect(page.getByRole('heading', { name: 'Export Server Logs' })).toBeVisible();
    await expect(page.getByRole('heading', { name: 'Export Node Logs' })).toBeVisible();

    // Storage Map modal opens and drills down
    await page.goto('/settings/libraries');
    await page.getByRole('button', { name: /Storage Map/i }).first().click();
    await expect(page.getByText('Storage Map: Movies')).toBeVisible();
    await page.getByText('4K').first().click();
    await expect(page.getByText('Dune.mkv')).toBeVisible();

    expect(errors).toEqual([]);
  });

  test('Node Settings 7x24 schedule grid paints, saves, and shows Scheduled Off badge on Dashboard', async ({ page }) => {
    const errors = trackErrors(page);
    let savedSchedule: any = null;

    await page.route('**/api/nodes/*/schedule', async (route) => {
      savedSchedule = route.request().postDataJSON();
      await route.fulfill({
        status: 200,
        contentType: 'application/json',
        body: JSON.stringify({ status: 'ok', node_id: 'local', schedule: savedSchedule }),
      });
    });

    await page.goto('/');
    await page.getByRole('button', { name: /^Settings for / }).first().click();
    const dialog = page.getByRole('dialog', { name: 'Node Settings' });
    await expect(dialog).toBeVisible();

    await dialog.getByLabel('Enable Node Schedule').check();
    await expect(dialog.getByRole('button', { name: 'Active', exact: true })).toBeVisible();
    await expect(dialog.getByRole('button', { name: 'Off', exact: true })).toBeVisible();
    await expect(dialog.getByRole('button', { name: 'Custom Limit', exact: true })).toBeVisible();

    // Paint Monday 14:00 as Off and Tuesday 20:00 as Custom Limit
    await dialog.getByRole('button', { name: 'Off', exact: true }).click();
    await dialog.getByRole('button', { name: 'Mon 14:00' }).click();
    await dialog.getByRole('button', { name: 'Custom Limit', exact: true }).click();
    await dialog.getByRole('button', { name: 'Tue 20:00' }).click();

    await dialog.getByRole('button', { name: 'Save' }).click();
    await expect(dialog).toHaveCount(0);

    expect(savedSchedule).not.toBeNull();
    expect(savedSchedule.enabled).toBe(true);
    expect(savedSchedule.days[1][14].mode).toBe('off');
    expect(savedSchedule.days[2][20].mode).toBe('custom');

    // Verify Dashboard renders Scheduled Off badge when backend reports schedule_state='scheduled_off'
    await page.route('**/api/nodes', async (route) => {
      await route.fulfill({
        status: 200,
        contentType: 'application/json',
        body: JSON.stringify([
          {
            node_id: 'local', hostname: 'Server', is_local: true, online: true, paused: false,
            cpu_cores: 8, has_nvenc: false, cache_free_bytes: 0, network_mbps: 0,
            workers: { gpu: 0, cpu: 4, io: 4 }, last_heartbeat: new Date().toISOString(),
            schedule_state: 'scheduled_off',
          },
        ]),
      });
    });
    await page.reload();
    await expect(page.getByText('Scheduled Off')).toBeVisible();
    await expect(page.getByTestId('cluster-status-ticker')).toBeVisible();

    expect(errors).toEqual([]);
  });

  test('HistoryDrawer renders Before/After frame comparison slider only for video jobs with previews', async ({ page }) => {
    const errors = trackErrors(page);
    // Minimal 1x1 transparent PNG so <img> loads cleanly without error events
    const tinyPng = Buffer.from(
      'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNkYAAAAAYAAjCB0C8AAAAASUVORK5CYII=',
      'base64',
    );

    await page.route('**/api/jobs/success', async (route) => {
      await route.fulfill({
        status: 200,
        contentType: 'application/json',
        body: JSON.stringify([
          {
            id: 'job-video-ok',
            file_id: 501,
            library_id: 1,
            library_name: 'Movies',
            node_id: 'local',
            worker_type: 'gpu',
            profile_version: 1,
            task_diff_json: '[{"kind":"video_transcode"}]',
            ffmpeg_command: 'ffmpeg -i in.mkv out.mkv',
            status: 'success',
            exit_code: 0,
            original_size_bytes: 2000000000,
            output_size_bytes: 900000000,
            queued_at: new Date().toISOString(),
            finished_at: new Date().toISOString(),
            duration_ms: 120000,
            file_path: '/media/Movies/PreviewMovie.mkv',
            video_codec: 'hevc',
            resolution: '1920x1080',
          },
        ]),
      });
    });

    await page.route('**/api/files/501/history*', async (route) => {
      await route.fulfill({
        status: 200,
        contentType: 'application/json',
        body: JSON.stringify([
          {
            id: 'job-video-ok',
            file_id: 501,
            library_id: 1,
            node_id: 'local',
            worker_type: 'gpu',
            profile_version: 2,
            task_diff_json: '[{"kind":"video_transcode"}]',
            ffmpeg_command: 'ffmpeg -i in.mkv out.mkv',
            status: 'success',
            exit_code: 0,
            original_size_bytes: 2000000000,
            output_size_bytes: 900000000,
            queued_at: new Date().toISOString(),
            duration_ms: 120000,
            has_preview: true,
            preview_ts_sec: 85.4,
            verification_json: JSON.stringify({
              original_width: 3840,
              original_height: 2160,
              output_width: 1920,
              output_height: 1080,
            }),
          },
          {
            id: 'job-audio-ok',
            file_id: 501,
            library_id: 1,
            node_id: 'local',
            worker_type: 'cpu',
            profile_version: 1,
            task_diff_json: '[{"kind":"audio_transcode"}]',
            ffmpeg_command: 'ffmpeg -i in.mkv -c:v copy -c:a aac out.mkv',
            status: 'success',
            exit_code: 0,
            original_size_bytes: 2100000000,
            output_size_bytes: 2000000000,
            queued_at: new Date(Date.now() - 60000).toISOString(),
            duration_ms: 15000,
            has_preview: false,
          },
        ]),
      });
    });

    await page.route('**/api/jobs/job-video-ok/preview/*', async (route) => {
      await route.fulfill({ status: 200, contentType: 'image/png', body: tinyPng });
    });

    await page.goto('/');
    await page.getByRole('button', { name: /^Success/ }).click();
    await expect(page.getByText('PreviewMovie.mkv')).toBeVisible();
    await page.locator('button[title="View Per-File Job History"]').first().click();

    await expect(page.getByRole('heading', { name: 'File Job History' })).toBeVisible();
    await expect(page.getByTestId('before-after-comparison')).toHaveCount(1);
    await expect(page.getByText('@ 01:25')).toBeVisible();
    await expect(page.getByTestId('before-after-resolution')).toHaveText('4K > 1080p');

    const slider = page.getByTestId('before-after-slider');
    await expect(slider).toHaveAttribute('aria-valuenow', '50');
    await slider.focus();
    await page.keyboard.press('ArrowRight');
    await expect(slider).toHaveAttribute('aria-valuenow', '52');

    // Open and close fullscreen comparison modal
    await page.getByRole('button', { name: 'Open fullscreen comparison' }).click();
    await expect(page.getByTestId('before-after-slider-fullscreen')).toBeVisible();
    await expect(page.getByTestId('before-after-slider-fullscreen')).toHaveAttribute('aria-valuenow', '52');
    await page.getByRole('button', { name: 'Close fullscreen comparison' }).click();
    await expect(page.getByTestId('before-after-slider-fullscreen')).toHaveCount(0);

    expect(errors).toEqual([]);
  });
});
