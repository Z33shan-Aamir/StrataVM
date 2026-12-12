import { renderMarkdown } from '/home/zeeshan/Projects/StrataVM/web/src/lib/markdown.ts';

const sample = `## Polyglot Benchmark Results

All **four** runtimes found exactly \`17984\` primes up to *200,000*. Chart saved to /workspace/polyglot_benchmark.svg.

| Language | Time (ms) | Primes |
| :--- | ---: | :---: |
| C++20 | 1.8 | 17984 |
| Go | 3.2 | 17984 |
| Node.js | 9.7 | 17984 |
| Python 3.12 | 48.1 | 17984 |

### Key Takeaways
1. **C++20** was fastest (native \`-O2\`).
2. Python was ~26x slower:
   - interpreter overhead
   - no JIT
3. See [Firecracker](https://firecracker-microvm.github.io) or https://example.com/docs.

- [x] Verified counts
- [ ] Optimize Python

> Note: everything ran inside an isolated microVM.

\`\`\`python
print("<script>alert(1)</script>")
\`\`\`

---
Raw html <img src=x onerror=alert(1)> and [bad](javascript:alert(1)) stay inert. snake_case_name stays.`;

console.log(renderMarkdown(sample));
