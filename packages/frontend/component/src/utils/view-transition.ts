const setScope = (scope: string) =>
  document.body.setAttribute(`data-${scope}`, '');
const rmScope = (scope: string) =>
  document.body.removeAttribute(`data-${scope}`);

const isTransitionSkippedError = (err: unknown) =>
  err instanceof Error && err.name === 'AbortError';

const handleTransitionPromise = (
  promise: Promise<unknown> | undefined,
  onError?: (err: unknown) => void
) => {
  promise?.catch(err => {
    if (isTransitionSkippedError(err)) return;
    if (onError) {
      onError(err);
    } else {
      console.error('View transition failed:', err);
    }
  });
};

function runViewTransition(
  cb: () => Promise<unknown> | unknown,
  onError?: (err: unknown) => void
) {
  if (typeof document === 'undefined') return undefined;

  if (typeof document.startViewTransition === 'function') {
    const vt = document.startViewTransition(async () => {
      await cb();
    });
    handleTransitionPromise(vt.updateCallbackDone, onError);
    handleTransitionPromise(vt.ready, onError);
    handleTransitionPromise(vt.finished, onError);
    return vt;
  }

  Promise.resolve()
    .then(cb)
    .catch(err => {
      if (onError) {
        onError(err);
      } else {
        console.error(err);
      }
    });
  return undefined;
}

/**
 * Safely invokes `document.startViewTransition` and prevents unhandled rejections
 * when a transition is skipped by a newer `ViewTransition`.
 */
export function startViewTransition(
  cb: () => Promise<unknown> | unknown,
  onError?: (err: unknown) => void
): void {
  runViewTransition(cb, onError);
}

/**
 * A wrapper around `document.startViewTransition` that adds a scope attribute to the body element.
 */
export function startScopedViewTransition(
  scope: string | string[],
  cb: () => Promise<void> | void,
  options?: { timeout?: number }
) {
  if (typeof document === 'undefined') return;

  const logError = (err: unknown) =>
    console.error(`View transition[${scope}] failed: ${err}`);

  if (typeof document.startViewTransition === 'function') {
    const scopes = Array.isArray(scope) ? scope : [scope];
    const timeout = options?.timeout ?? 2000;

    scopes.forEach(setScope);

    const vt = runViewTransition(cb, logError);
    if (!vt) {
      scopes.forEach(rmScope);
      return;
    }

    let timer: ReturnType<typeof setTimeout> | undefined;
    const timeoutPromise = new Promise<void>((_, reject) => {
      timer = setTimeout(() => reject(new Error('View transition timeout')), timeout);
    });

    Promise.race([vt.finished, timeoutPromise])
      .catch(err => {
        if (!isTransitionSkippedError(err)) {
          logError(err);
        }
      })
      .finally(() => {
        if (timer) clearTimeout(timer);
        scopes.forEach(rmScope);
      });
  } else {
    startViewTransition(cb, logError);
  }
}

export function vtScopeSelector(scope: string) {
  return `[data-${scope}]`;
}
