<script lang="ts">
	import '../app.css';
	let { children } = $props();
</script>

<div class="relative min-h-screen bg-[#09090B] text-zinc-100">
	<!-- Subtle Linear/Raycast ambient radial glow accents -->
	<div
		aria-hidden="true"
		class="pointer-events-none fixed inset-x-0 top-0 -z-0 h-[520px] overflow-hidden"
	>
		<div
			class="absolute left-1/2 top-[-160px] h-[440px] w-[820px] -translate-x-1/2 rounded-full opacity-35 blur-[130px]"
			style="background: radial-gradient(circle, rgba(56,189,248,0.28) 0%, rgba(99,102,241,0.16) 45%, transparent 72%);"
		></div>
		<div
			class="absolute right-[-120px] top-[80px] h-[300px] w-[360px] rounded-full opacity-20 blur-[110px]"
			style="background: radial-gradient(circle, rgba(16,185,129,0.26) 0%, transparent 70%);"
		></div>
	</div>

	<div class="relative z-10">
		{@render children()}
	</div>
</div>
