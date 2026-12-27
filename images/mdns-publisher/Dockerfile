# mdns-publisher: announce cluster services on the LAN over mDNS/DNS-SD.
FROM python:3.13-slim

WORKDIR /app

COPY requirements.txt .
RUN pip install --no-cache-dir -r requirements.txt

COPY publisher.py .

# nobody:nogroup. mDNS uses port 5353, so no privileged port is needed.
USER 65534:65534

ENTRYPOINT ["python", "-u", "publisher.py"]
