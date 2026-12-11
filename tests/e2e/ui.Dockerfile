# syntax=docker/dockerfile:1@sha256:572cebbc2b15e6f84c077742952674889cb63cd5e9b80abdffcbe587b6f19183
# Browser test runner for tests/e2e/ui.sh: Playwright with Chromium and
# Firefox, plus axe-core. The image tag must match @playwright/test in
# web/package.json; scripts/pin-playwright-image.sh sets tag and digest,
# and Renovate keeps both in step afterwards (group "Playwright").
FROM mcr.microsoft.com/playwright:v1.65.2-noble@sha256:d25b33f3d4d72b7cdc149823ebe8ced8df5d9cd2ceb543cfc92e1bfac071d2e5

# The image ships an LTS Node release, older than the >=26 the web build
# requires. The tests only run the Playwright CLI, so the engine check is
# relaxed for this install alone; the lockfile still applies.
ENV HOME=/tmp npm_config_ignore_scripts=true
RUN npm install --global pnpm@12.23.0
WORKDIR /src/web
COPY web/package.json web/pnpm-lock.yaml web/pnpm-workspace.yaml ./
RUN pnpm install --frozen-lockfile --config.engine-strict=false
COPY web/playwright.config.ts ./
COPY web/e2e/ e2e/
COPY tests/e2e/fixtures/ /src/tests/e2e/fixtures/

# Run as an unprivileged account with a fixed UID (like the other images):
# Firefox needs a real account with a home folder. Results go to /out and
# are copied out by ui.sh.
RUN useradd --uid 10001 --user-group --create-home --shell /usr/sbin/nologin pixtest \
 && install -d -o 10001 -g 10001 /out
USER 10001:10001
ENV HOME=/home/pixtest PW_OUTPUT=/out
CMD ["node_modules/.bin/playwright", "test"]
