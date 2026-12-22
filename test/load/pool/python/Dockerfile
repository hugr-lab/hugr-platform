# The load's Python pool client (spec 034): hugr-acl from PyPI, run as a Job in the namespace load
FROM python:3.12-slim
RUN pip install --no-cache-dir hugr-acl==0.2.0 && useradd --uid 10001 --create-home load
USER 10001
WORKDIR /home/load
COPY worker.py /home/load/worker.py
ENTRYPOINT ["python3", "/home/load/worker.py"]
