import type { HostModel } from "@legion/pi-shared/pi-types";
import { CardAges, type CardAgesDeps, cardTimes, NO_CARD_TIMES } from "../src/card-age";

/** Full-history test adapter: card-age scenarios supply branches; production supplies the
 *  reducer's CardTimes answer. Both exercise the same CardAges implementation. */
export class FullHistoryCardAges {
  readonly #ages: CardAges;
  constructor(deps: CardAgesDeps) {
    this.#ages = new CardAges(deps);
  }

  written(message: unknown, session: string, branch: () => readonly unknown[]): void {
    const events = this.#ages.writtenEvents(message, session).map(({ event }) => event);
    this.#ages.written(
      message,
      session,
      events.length === 0 ? NO_CARD_TIMES : cardTimes(branch(), events)
    );
  }

  annotate(
    messages: readonly unknown[],
    branch: () => readonly unknown[],
    session: string,
    model?: HostModel
  ) {
    const events = this.#ages.requestEvents(messages, session).map(({ event }) => event);
    return this.#ages.annotate(
      messages,
      events.length === 0 ? NO_CARD_TIMES : cardTimes(branch(), events),
      session,
      model
    );
  }
}
