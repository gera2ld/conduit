/** The part of a run that decides when each step may go ahead. */
export interface Schedule<T> {
  /**
   * Resolve once step `id` has finished, on behalf of step `waiter`. Throws if the step
   * does not exist, or if it is itself waiting, directly or not, for `waiter`.
   */
  wait(waiter: string | undefined, id: string): Promise<T>;
  /** Resolves with every result, or rejects with the first failure. */
  all: Promise<T[]>;
}

/** Start every step at once; each one waits for the steps it turns out to read. */
export function schedule<T>(ids: readonly string[], run: (id: string) => Promise<T>): Schedule<T> {
  const finished = new Set<string>();
  const waitsFor = new Map<string, Set<string>>(ids.map((id) => [id, new Set()]));

  /** The chain of waits from one step to another, if there is one. */
  const findPath = (from: string, to: string, seen = new Set<string>()): string[] | undefined => {
    if (from === to) return [to];
    if (seen.has(from)) return undefined;
    seen.add(from);
    for (const next of waitsFor.get(from)!) {
      const path = findPath(next, to, seen);
      if (path) return [from, ...path];
    }
    return undefined;
  };

  // Deferred by a tick, so that every promise is registered before any step runs.
  const started = Promise.resolve();
  const results = new Map(
    ids.map((id) => [
      id,
      started.then(async () => {
        const result = await run(id);
        finished.add(id);
        return result;
      }),
    ]),
  );

  return {
    async wait(waiter, id) {
      const result = results.get(id);
      if (!result) throw new Error(`unknown step "${id}"`);
      if (waiter !== undefined && !finished.has(id)) {
        const path = findPath(id, waiter);
        if (path) {
          throw new Error(`Cycle detected in conduit steps: ${[waiter, ...path].join(" -> ")}`);
        }
        waitsFor.get(waiter)!.add(id);
      }
      return result;
    },
    all: Promise.all(results.values()),
  };
}
