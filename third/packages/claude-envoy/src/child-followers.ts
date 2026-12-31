export interface ChildFollower {
  stop(): void
}

export class ChildFollowers {
  readonly #open: (id: string) => ChildFollower
  readonly #followers = new Map<string, ChildFollower>()

  constructor(open: (id: string) => ChildFollower) {
    this.#open = open
  }

  follow(ids: readonly string[]): void {
    const kept = new Set(ids)
    for (const [id, follower] of this.#followers) {
      if (kept.has(id)) continue
      this.#followers.delete(id)
      follower.stop()
    }
    for (const id of kept) {
      if (!this.#followers.has(id)) this.#followers.set(id, this.#open(id))
    }
  }
}
