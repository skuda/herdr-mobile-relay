const answerAt = ({ target }: Event) => (target as Element).closest('.agent-actions .button, .approval-choices .button');

/** Drops a tap on an answer that began elsewhere: Chromium sends it to the button under the finger at release,
 *  which can belong to the next dialog. */
export function guardAnswerPresses(): void {
  let pressed: Element | null | undefined;
  document.addEventListener('pointerdown', (event) => { pressed = answerAt(event); }, true);
  document.addEventListener('click', (event) => {
    const answer = answerAt(event);
    // A click from the keyboard has detail 0.
    if (answer && event.detail && pressed !== undefined && pressed !== answer) event.stopPropagation();
  }, true);
}
