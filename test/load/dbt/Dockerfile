# The load test's ETL (spec 020): dbt on duckdb at the node's duckdb version, the platform attached through quack -
# run as a Job in the namespace load
FROM python:3.12-slim
RUN pip install --no-cache-dir duckdb==2.0.1 dbt-duckdb==1.11.1 \
    && useradd --uid 10001 --create-home load
USER 10001
WORKDIR /home/load/etl
RUN python3 -c "import duckdb; duckdb.sql('INSTALL httpfs; INSTALL quack')"
COPY --chown=10001 . /home/load/etl
ENTRYPOINT ["python3", "/home/load/etl/run.py"]
