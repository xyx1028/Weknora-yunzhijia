"""Streaming transport for the pinned CodeWiki runtime.

Keep prompts, generated text and reasoning out of diagnostic output. Only a
completed response may reach the clustering parser or execute an agent tool.
"""

import time
import uuid

import httpx
from openai.types.chat import ChatCompletion


IDLE_TIMEOUT = 120.0


def stream_timeout():
    # httpx read timeout is the gap between received bytes, not total runtime.
    # WeKnora still enforces the outer task deadline and process cancellation.
    return httpx.Timeout(IDLE_TIMEOUT, connect=10.0)


class StreamProgress:
    def __init__(self):
        self.request_id = uuid.uuid4().hex[:12]
        self.started = self.last_report = time.monotonic()
        self.events = 0
        self.content_chars = 0
        self.reasoning_chars = 0

    def observe(self, content_chars=0, reasoning_chars=0):
        self.events += 1
        self.content_chars += content_chars
        self.reasoning_chars += reasoning_chars
        if time.monotonic() - self.last_report >= 10:
            self.report("receiving")

    def report(self, state):
        self.last_report = time.monotonic()
        print(
            f"[CodeWiki stream] request={self.request_id} state={state} "
            f"events={self.events} content_chars={self.content_chars} "
            f"reasoning_chars={self.reasoning_chars} "
            f"elapsed_seconds={self.last_report - self.started:.1f}",
            flush=True,
        )


def complete_stream(client, **kwargs):
    """Collect SSE deltas using the SDK, preserving usage and finish reason.

    Partial text is never returned after EOF, a length limit or a transport
    failure. The caller owns its existing token-parameter fallback behavior.
    """
    progress = StreamProgress()
    content = []
    usage = None
    finish_reason = None
    response_model = kwargs["model"]
    response_id = ""
    created = 0
    progress.report("starting")
    try:
        with client.chat.completions.create(
            **kwargs,
            stream=True,
            stream_options={"include_usage": True},
            timeout=stream_timeout(),
        ) as stream:
            for chunk in stream:
                response_id = chunk.id or response_id
                response_model = chunk.model or response_model
                created = chunk.created or created
                if chunk.usage is not None:
                    usage = chunk.usage
                text_chars = reasoning_chars = 0
                for choice in chunk.choices:
                    if choice.index not in (0, None):
                        continue
                    if choice.delta.content:
                        content.append(choice.delta.content)
                        text_chars += len(choice.delta.content)
                    reasoning_chars += len(getattr(choice.delta, "reasoning_content", None) or "")
                    if choice.delta.tool_calls:
                        raise RuntimeError("Unexpected tool call in a text completion")
                    if choice.finish_reason is not None:
                        finish_reason = choice.finish_reason
                progress.observe(text_chars, reasoning_chars)
        if finish_reason != "stop":
            raise RuntimeError(
                f"Incomplete CodeWiki stream (finish_reason={finish_reason!r}); "
                "partial response discarded"
            )
        response = ChatCompletion(
            id=response_id,
            created=created,
            model=response_model,
            object="chat.completion",
            choices=[{
                "index": 0,
                "finish_reason": finish_reason,
                "message": {"role": "assistant", "content": "".join(content)},
            }],
            usage=usage,
        )
        progress.report("complete")
        return response
    except BaseException:
        progress.report("failed")
        raise


async def model_request_stream(model, messages, model_settings, model_request_parameters):
    """Use Pydantic AI's native delta assembler for text and tool arguments.

    Keep agent.run semantics: tools receive the entire assembled response
    only after the stream finishes, so an incomplete tool never executes.
    """
    from pydantic_ai.exceptions import UnexpectedModelBehavior

    settings = dict(model_settings or {})
    settings.setdefault("timeout", stream_timeout())
    progress = StreamProgress()
    progress.report("starting")
    try:
        async with model.request_stream(messages, settings, model_request_parameters) as stream:
            async for _ in stream:
                progress.observe()
            response = stream.get()
        if response.state != "complete" or response.finish_reason not in ("stop", "tool_call"):
            raise UnexpectedModelBehavior("Incomplete CodeWiki agent stream; partial response discarded")
        progress.report("complete")
        return response
    except BaseException:
        progress.report("failed")
        raise
