const candidatePattern = /https?:\/\/[^\s"'<>`]+/g;

const trailingPunctuation = /[.,:;!?)\]}]+$/;

export function sortQueryParameters(text: string): string {
  return text.replace(candidatePattern, (match) => {
    const trailing = trailingPunctuation.exec(match)?.[0] ?? "";
    const candidate = match.slice(0, match.length - trailing.length);
    const question = candidate.indexOf("?");
    if (question < 0) return match;
    try {
      new URL(candidate);
    } catch {
      return match;
    }
    const hash = candidate.indexOf("#", question);
    const end = hash < 0 ? candidate.length : hash;
    const parameters = new URLSearchParams(candidate.slice(question + 1, end));
    parameters.sort();
    return `<url ${candidate.slice(0, question)}?${parameters.toString()}${candidate.slice(end)}>${trailing}`;
  });
}
