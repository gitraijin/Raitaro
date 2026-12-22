"""Ends the TCP connections of the test VMs in this container and opens them
again to the outside. pasta, the network of a rootless container, answers one
lost packet of a forwarded connection with the same data over and over, at full
speed, until nothing else gets through; the kernel here does it properly."""
import asyncio, socket, struct


async def pump(reader, writer):
    try:
        while data := await reader.read(1 << 16):
            writer.write(data)
            await writer.drain()
        writer.write_eof()
    except OSError:
        writer.close()


async def serve(reader, writer):
    # SO_ORIGINAL_DST: where the VM wanted to go
    port, ip = struct.unpack("!2xH4s8x", writer.get_extra_info("socket").getsockopt(socket.SOL_IP, 80, 16))
    out = None
    try:
        there, out = await asyncio.wait_for(asyncio.open_connection(socket.inet_ntoa(ip), port), 20)
        await asyncio.gather(pump(reader, out), pump(there, writer))
    except (OSError, asyncio.TimeoutError):
        pass
    finally:
        for w in (writer, out):
            if w: w.close()


async def main():
    async with await asyncio.start_server(serve, "10.55.0.1", 3129) as s:
        await s.serve_forever()

asyncio.run(main())
