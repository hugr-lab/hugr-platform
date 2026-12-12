-- the day's trips from the platform's DuckLake, kept as an intermediate table in the platform - in its OLTP store or
-- in the DuckLake (var stage)
{{ config(materialized='table', database='taxi', schema=var('stage'), alias='stg_trips_' ~ var('runner')) }}
select cast(tpep_pickup_datetime as date) as day, VendorID as vendor, PULocationID as zone, fare_amount
from taxi.trips
where cast(tpep_pickup_datetime as date) = date '2024-01-01' + {{ var('day_offset') }}
