<script lang="ts">
  import CardFrame from '../lib/components/CardFrame.svelte';

  // Test harness: the hold is the parent's state, and the release must follow it without resending the face.
  let { onautoplayed }: { onautoplayed?: () => void } = $props();
  let hold = $state(true);
  let current = $state('<p>one</p>');
</script>

<CardFrame
  html={current}
  css=""
  bodyClass="card"
  side="answer"
  mediaBase=""
  autoplay={true}
  holdAutoplay={hold}
  {onautoplayed}
  title="Card face"
/>
<button type="button" data-testid="harness-release" onclick={() => (hold = false)}>release</button>
<button type="button" data-testid="harness-hold" onclick={() => (hold = true)}>hold</button>
<button type="button" data-testid="harness-next" onclick={() => (current = '<p>two</p>')}>next</button>
