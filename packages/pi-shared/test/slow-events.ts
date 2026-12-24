export function spin(micros: number): void {
  const end = performance.now() + micros / 1_000;
  while (performance.now() < end);
}

export function olderEvents(count: number, micros: number, onRead?: () => void): object[] {
  return Array.from({ length: count }, (_, index) =>
    Object.defineProperties(
      { content: `older ${index}`, id: `older-${index}`, origin: "Oh My Pi" },
      {
        role: { enumerable: true, value: "event" },
        timestamp: { enumerable: true, value: 50 },
        tag: {
          get() {
            onRead?.();
            spin(micros);
            return undefined;
          },
        },
      }
    )
  );
}
