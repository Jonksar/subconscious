# Prior art

The design follows [letta-ai/claude-subconscious](https://github.com/letta-ai/claude-subconscious): research
runs in a detached worker, and a later hook event delivers the result. The differences: the researcher is a
plain Codex thread instead of a Letta agent, memory lives in Hindsight, and silence is the default.

| Project | What it does | How subconscious differs |
|---|---|---|
| [letta-ai/claude-subconscious](https://github.com/letta-ai/claude-subconscious) | A persistent Letta agent watches the transcript and whispers into later prompts | Per-prompt research with an explicit speak-or-stay-silent decision; no Letta account |
| [Letta sleep-time agents](https://docs.letta.com/guides/agents/architectures/sleeptime) and [Sleep-time Compute](https://arxiv.org/abs/2504.13171) | A background agent rewrites shared memory between turns | Researches the current request and does not rewrite memory |
| [claude-mem](https://github.com/thedotmack/claude-mem) | Captures tool use, summarises it and injects it at session start | Nothing is injected unless it passes the bar; also searches the web |
| [Hindsight](https://github.com/vectorize-io/hindsight) | Agent memory with retain, recall and reflect | It is the memory subconscious reads, not a researcher |
| [Graphiti](https://github.com/getzep/graphiti) | Temporal knowledge graph for agent memory | A memory layer with no decision about when to speak |
| [Proactive Agent](https://arxiv.org/abs/2410.12361) | Research on when an assistant should offer help unasked, with accept and reject labels | The same question, asked for desktop activity instead of coding requests |
| [LangChain ambient agents](https://blog.langchain.com/introducing-ambient-agents) | Agents that act on background signals and ask for input only when needed | The same silence-by-default idea, applied to an inbox |

The public benchmarks closest to the speak-or-stay-silent decision are compared in
[`evals/README.md`](../evals/README.md#why-not-a-public-benchmark).
