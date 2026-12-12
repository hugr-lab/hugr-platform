# The load test's quack clients (spec 020): duckdb's own Python package at the node's duckdb version, httpfs and quack
# from duckdb's repository - run as a Job in the namespace load
FROM python:3.12-slim
RUN pip install --no-cache-dir duckdb==2.0.1 \
    && useradd --uid 10001 --create-home load
USER 10001
WORKDIR /home/load
RUN python3 -c "import duckdb; duckdb.sql('INSTALL httpfs; INSTALL quack')"
COPY worker.py /home/load/worker.py
ENTRYPOINT ["python3", "/home/load/worker.py"]
