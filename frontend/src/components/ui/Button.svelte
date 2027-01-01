<script module lang="ts">
  // Where the press began that has no click yet.
  let pressed: Node | null = null;
  const forget = () => { pressed = null; };
  document.addEventListener('pointerdown', ({ target }) => { pressed = target as Node; }, true);
  document.addEventListener('pointercancel', forget, true);
  window.addEventListener('click', forget); // after the button's own handler
</script>

<script lang="ts">
  import type { HTMLButtonAttributes } from 'svelte/elements';
  import type { Snippet } from 'svelte';

  type Props = HTMLButtonAttributes & {
    variant?: 'default' | 'secondary' | 'danger' | 'ghost' | 'trust';
    size?: 'default' | 'sm' | 'icon';
    children?: Snippet;
    /** Like onclick, but ignores a tap that did not start here: Chromium sends it to the button under the finger at release. */
    onpress?: () => void;
  };

  let { variant = 'default', size = 'default', class: className = '', children, type = 'button', onpress, ...rest }: Props = $props();
  const answer = $derived(onpress && {
    // A click from the keyboard has detail 0, and a screen reader can click without a press.
    onclick: (event: MouseEvent) => {
      if (event.detail === 0 || !pressed || (event.currentTarget as Node).contains(pressed)) onpress();
    },
  });
</script>

<button {type} class={`button button-${variant} button-${size} ${className}`} {...rest} {...answer}>
  {@render children?.()}
</button>
